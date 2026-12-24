package runner

// Trial leases: how runners take work without stepping on each other.
//
// A runner claims queued trials with SELECT ... FOR UPDATE SKIP LOCKED, sets
// lease_owner and lease_expires_at, and must renew before the lease runs
// out. If it dies, the reaper sees the expired lease and requeues the trial
// (an infra failure, so attempts counts it against max_attempts).
//
// The spec tests for this file run against Postgres (spec/m4_lease_test.go
// needs TEST_DATABASE_URL). BUILD_GUIDE steps 5 and 11.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
)

// LeaseDuration is how long a claim or renewal holds a trial.
const LeaseDuration = 60 * time.Second

// Claim leases up to limit queued trials to runnerID.
//
// Requirements (each has a spec test):
//   - two runners claiming at once never get the same trial;
//   - a tenant never exceeds tenants.max_concurrent_trials leased+running;
//   - an experiment never exceeds its own limits.max_concurrency, if set (a
//     swarm phase is an experiment, so this is the swarm's cap too), and one
//     at its cap doesn't hold back the tenant's other experiments;
//   - fair across tenants: one tenant's 100k queued trials must not starve
//     another tenant's 1 (hint: a window function ranking each tenant's
//     queued trials, then ordering by that rank);
//   - within a tenant: higher priority first, then oldest queued_at;
//   - claimed trials get status=leased, attempts+1, lease fields set.
func Claim(ctx context.Context, q db.DBTX, runnerID string, limit int, now time.Time, lease time.Duration) ([]db.Trial, error) {
	if limit <= 0 {
		return nil, nil
	}
	// 1. Lock every tenant that has queued work, in id order (so two
	// claims can't deadlock). Claims for the same tenant now take turns,
	// which makes the concurrency cap exact: the count below can't be
	// raced by another runner's claim. This serializes claims per tenant;
	// the lease benchmark (step 15) says whether that ever matters.
	rows, err := q.Query(ctx, `SELECT id FROM tenants
		WHERE id IN (SELECT DISTINCT tenant_id FROM trials WHERE status = 'queued')
		ORDER BY id FOR UPDATE`)
	if err != nil {
		return nil, fmt.Errorf("claim: lock tenants: %w", err)
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("claim: lock tenants: %w", err)
	}
	if len(tenants) == 0 {
		return nil, nil
	}

	// 2. A separate statement, so under READ COMMITTED it sees what the
	// previous holder of those locks committed.
	//
	//   room    each tenant's max_concurrent_trials minus its leased+running
	//   exps    each experiment with queued work, and how many trials it may
	//           add: the least of limit, the tenant's room, and its own
	//           max_concurrency (NULL when unset, which LEAST ignores) minus
	//           its leased+running
	//   ranked  the head of each experiment's queue (priority, then age),
	//           ranked within the tenant
	//   picked  at most room rows per tenant, ordered by that rank across
	//           tenants, so the first trial of every tenant comes before the
	//           second of any: a tenant with 100k queued can't starve one
	//           with a single trial.
	//
	// SKIP LOCKED still guards the rows themselves.
	rows, err = q.Query(ctx, `
		WITH room AS (
			SELECT t.id AS tenant_id,
				t.max_concurrent_trials - (SELECT count(*) FROM trials a
					WHERE a.tenant_id = t.id AND a.status IN ('leased', 'running')) AS room
			FROM tenants t WHERE t.id = ANY($4)
		),
		exps AS (
			SELECT e.id, e.tenant_id, r.room AS tenant_room,
				GREATEST(0, LEAST($3::bigint, r.room,
					(e.spec->'limits'->>'max_concurrency')::bigint - (SELECT count(*) FROM trials a
						WHERE a.experiment_id = e.id AND a.status IN ('leased', 'running')))) AS room
			FROM room r JOIN experiments e ON e.tenant_id = r.tenant_id
			WHERE r.room > 0
				AND EXISTS (SELECT 1 FROM trials q WHERE q.experiment_id = e.id AND q.status = 'queued')
		),
		ranked AS (
			SELECT x.id, x.priority, x.queued_at, e.tenant_room,
				row_number() OVER (PARTITION BY e.tenant_id ORDER BY x.priority DESC, x.queued_at, x.id) AS rank
			FROM exps e
			CROSS JOIN LATERAL (
				SELECT q.id, q.priority, q.queued_at FROM trials q
				WHERE q.tenant_id = e.tenant_id AND q.experiment_id = e.id AND q.status = 'queued'
				ORDER BY q.priority DESC, q.queued_at, q.id
				LIMIT e.room
			) x
		),
		picked AS (
			SELECT id FROM ranked
			WHERE rank <= tenant_room
			ORDER BY rank, priority DESC, queued_at, id
			LIMIT $3::bigint
		)
		UPDATE trials
		SET status = 'leased', lease_owner = $1, lease_expires_at = $2, attempts = attempts + 1
		WHERE id IN (
			SELECT id FROM trials
			WHERE id IN (SELECT id FROM picked) AND status = 'queued'
			FOR UPDATE SKIP LOCKED
		)
		RETURNING *`, runnerID, now.Add(lease), limit, tenants)
	if err != nil {
		return nil, fmt.Errorf("claim: %w", err)
	}
	trials, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.Trial])
	if err != nil {
		return nil, fmt.Errorf("claim: %w", err)
	}
	sortClaimed(trials)
	return trials, nil
}

// sortClaimed puts claimed trials in run order. RETURNING gives rows in no
// particular order.
func sortClaimed(trials []db.Trial) {
	sort.Slice(trials, func(i, j int) bool {
		a, b := trials[i], trials[j]
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		if !a.QueuedAt.Equal(b.QueuedAt) {
			return a.QueuedAt.Before(b.QueuedAt)
		}
		return a.ID.String() < b.ID.String()
	})
}

// Renew extends the leases runnerID still holds. It returns the ids it has
// LOST (reaped, or cancel_requested) so the runner stops those sandboxes.
func Renew(ctx context.Context, q db.DBTX, runnerID string, trialIDs []uuid.UUID, now time.Time, lease time.Duration) ([]uuid.UUID, error) {
	if len(trialIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `UPDATE trials SET lease_expires_at = $3
		WHERE id = ANY($2) AND lease_owner = $1 AND status IN ('leased', 'running') AND NOT cancel_requested
		RETURNING id`, runnerID, trialIDs, now.Add(lease))
	if err != nil {
		return nil, fmt.Errorf("renew: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("renew: %w", err)
	}
	still := make(map[uuid.UUID]bool, len(held))
	for _, id := range held {
		still[id] = true
	}
	var lost []uuid.UUID
	for _, id := range trialIDs {
		if !still[id] {
			lost = append(lost, id)
		}
	}
	return lost, nil
}

// Complete records a final outcome, only if runnerID still holds the lease.
//
// It returns false when it doesn't: the trial was reaped and maybe re-run
// elsewhere, so this late result must be dropped, not written over the new
// attempt (the classic zombie-worker bug).
func Complete(ctx context.Context, q db.DBTX, runnerID string, trialID uuid.UUID, outcome Outcome, now time.Time) (bool, error) {
	// The lease_owner and status conditions are the fence: a runner whose
	// lease was reaped (and maybe re-claimed by another) changes nothing.
	var experimentID uuid.UUID
	err := q.QueryRow(ctx, `UPDATE trials
		SET status = $3, failure_kind = NULLIF($4, ''), error = NULLIF($5, ''), exit_code = $6,
			finished_at = $7, lease_expires_at = NULL
		WHERE id = $1 AND lease_owner = $2 AND status IN ('leased', 'running')
		RETURNING experiment_id`,
		trialID, runnerID, outcome.Status, outcome.FailureKind, outcome.Error, outcome.ExitCode, now,
	).Scan(&experimentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("complete trial %s: %w", trialID, err)
	}
	if err := FinishExperimentIfDone(ctx, q, experimentID, now); err != nil {
		return false, err
	}
	return true, nil
}

// FinishExperimentIfDone marks an experiment finished once none of its
// trials is queued, leased or running.
//
// Two runners finishing an experiment's last two trials at once must not
// both decide "the other one is still running". So the experiment row is
// locked first, and the check runs as a separate statement after the lock
// is granted: under READ COMMITTED that statement sees whatever the lock's
// previous holder committed.
func FinishExperimentIfDone(ctx context.Context, q db.DBTX, experimentID uuid.UUID, now time.Time) error {
	var status string
	err := q.QueryRow(ctx, `SELECT status FROM experiments WHERE id = $1 FOR UPDATE`, experimentID).Scan(&status)
	if err != nil {
		return fmt.Errorf("lock experiment %s: %w", experimentID, err)
	}
	if status != "queued" && status != "running" {
		return nil
	}
	_, err = q.Exec(ctx, `UPDATE experiments SET status = 'finished', finished_at = $2
		WHERE id = $1 AND status IN ('queued', 'running')
		AND NOT EXISTS (SELECT 1 FROM trials WHERE experiment_id = $1 AND status IN ('queued', 'leased', 'running'))`,
		experimentID, now)
	if err != nil {
		return fmt.Errorf("finish experiment %s: %w", experimentID, err)
	}
	return nil
}

// ReapExpired requeues trials whose lease expired, and fails them (infra)
// when they are out of attempts. Safe to run from every runner at once.
// It returns how many rows it touched.
//
// A trial out of attempts fails as infra (its runners kept dying, which is
// never the model's fault); one whose experiment was cancelled becomes
// cancelled; the rest go back to the queue. SKIP LOCKED makes concurrent
// reapers split the work instead of waiting on each other, and every row
// is re-checked under its lock, so none is reaped twice.
func ReapExpired(ctx context.Context, q db.DBTX, now time.Time) (int64, error) {
	rows, err := q.Query(ctx, `
		WITH expired AS (
			SELECT id FROM trials
			WHERE status IN ('leased', 'running') AND lease_expires_at < $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE trials t SET
			status = CASE WHEN t.cancel_requested THEN 'cancelled'
				WHEN t.attempts >= t.max_attempts THEN 'failed' ELSE 'queued' END,
			failure_kind = CASE WHEN NOT t.cancel_requested AND t.attempts >= t.max_attempts THEN 'infra' END,
			error = CASE WHEN t.cancel_requested THEN 'cancelled while its runner was unreachable'
				WHEN t.attempts >= t.max_attempts THEN 'lease expired on every attempt (last runner: '
					|| coalesce(t.lease_owner, 'unknown') || ')' END,
			finished_at = CASE WHEN t.cancel_requested OR t.attempts >= t.max_attempts THEN $1::timestamptz END,
			started_at = CASE WHEN t.cancel_requested OR t.attempts >= t.max_attempts THEN t.started_at END,
			lease_owner = NULL,
			lease_expires_at = NULL
		FROM expired WHERE t.id = expired.id
		RETURNING t.experiment_id, t.status`, now)
	if err != nil {
		return 0, fmt.Errorf("reap: %w", err)
	}
	type reaped struct {
		ExperimentID uuid.UUID
		Status       string
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[reaped])
	if err != nil {
		return 0, fmt.Errorf("reap: %w", err)
	}
	finished := map[uuid.UUID]bool{}
	for _, r := range got {
		if r.Status != "queued" && !finished[r.ExperimentID] {
			finished[r.ExperimentID] = true
			if err := FinishExperimentIfDone(ctx, q, r.ExperimentID, now); err != nil {
				return 0, err
			}
		}
	}
	return int64(len(got)), nil
}
