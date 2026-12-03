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
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// LeaseDuration is how long a claim or renewal holds a trial.
const LeaseDuration = 60 * time.Second

// Claim leases up to limit queued trials to runnerID.
//
// Requirements (each has a spec test):
//   - two runners claiming at once never get the same trial;
//   - a tenant never exceeds tenants.max_concurrent_trials leased+running;
//   - fair across tenants: one tenant's 100k queued trials must not starve
//     another tenant's 1 (hint: a window function ranking each tenant's
//     queued trials, then ordering by that rank);
//   - within a tenant: higher priority first, then oldest queued_at;
//   - claimed trials get status=leased, attempts+1, lease fields set.
func Claim(ctx context.Context, q db.DBTX, runnerID string, limit int, now time.Time, lease time.Duration) ([]db.Trial, error) {
	if limit <= 0 {
		return nil, nil
	}
	// FOR UPDATE SKIP LOCKED: rows another runner's claim has locked are
	// skipped instead of waited on, so concurrent claims each get different
	// trials without queueing behind one another.
	rows, err := q.Query(ctx, `UPDATE trials
		SET status = 'leased', lease_owner = $1, lease_expires_at = $2, attempts = attempts + 1
		WHERE id IN (
			SELECT id FROM trials
			WHERE status = 'queued'
			ORDER BY priority DESC, queued_at, id
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		RETURNING *`, runnerID, now.Add(lease), limit)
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
	return nil, todo.Step(11)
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
func ReapExpired(ctx context.Context, q db.DBTX, now time.Time) (int64, error) {
	return 0, todo.Step(11)
}
