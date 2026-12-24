package runner

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
)

// queueTrials makes a tenant with maxConcurrent and n queued trials.
func queueTrials(t *testing.T, pool *pgxpool.Pool, maxConcurrent, n int) (tenantID, experimentID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	var taskSetID, taskID uuid.UUID
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(pool.QueryRow(ctx, `INSERT INTO tenants (slug, name, max_concurrent_trials) VALUES ($1, $1, $2) RETURNING id`,
		"t-"+uuid.NewString()[:8], maxConcurrent).Scan(&tenantID))
	must(pool.QueryRow(ctx, `INSERT INTO task_sets (tenant_id, name, version) VALUES ($1, 'ts', 'v') RETURNING id`, tenantID).Scan(&taskSetID))
	must(pool.QueryRow(ctx, `INSERT INTO tasks (tenant_id, task_set_id, external_id, spec, spec_hash) VALUES ($1, $2, 't', '{}', 'h') RETURNING id`, tenantID, taskSetID).Scan(&taskID))
	must(pool.QueryRow(ctx, `INSERT INTO experiments (tenant_id, name, spec, spec_hash, task_set_id) VALUES ($1, 'e', '{}', 'h', $2) RETURNING id`, tenantID, taskSetID).Scan(&experimentID))
	_, err := pool.Exec(ctx, `INSERT INTO trials (tenant_id, experiment_id, task_id, agent_name, runtime_name, model, fingerprint, plan, seed)
		SELECT $1, $2, $3, 'a', 'r', 'm', 'f', '{}', g FROM generate_series(1, $4) g`, tenantID, experimentID, taskID, n)
	must(err)
	return tenantID, experimentID
}

func TestTenantCapHoldsUnderConcurrentClaims(t *testing.T) {
	pool := dbtest.Fresh(t)
	queueTrials(t, pool, 5, 100)
	var mu sync.Mutex
	total := 0
	var wg sync.WaitGroup
	for r := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
				got, err := Claim(context.Background(), tx, "r"+string(rune('0'+r)), 5, time.Now(), LeaseDuration)
				mu.Lock()
				total += len(got)
				mu.Unlock()
				return err
			})
		}()
	}
	wg.Wait()
	if total != 5 {
		t.Fatalf("8 runners claimed %d trials of a tenant capped at 5", total)
	}
}

// setMaxConcurrency sets limits.max_concurrency in an experiment's spec.
func setMaxConcurrency(t *testing.T, pool *pgxpool.Pool, experimentID uuid.UUID, n int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE experiments
		SET spec = jsonb_build_object('limits', jsonb_build_object('max_concurrency', $2::bigint)) WHERE id = $1`,
		experimentID, n); err != nil {
		t.Fatal(err)
	}
}

func claimIn(t *testing.T, pool *pgxpool.Pool, runnerID string, limit int) []db.Trial {
	t.Helper()
	var got []db.Trial
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		got, err = Claim(context.Background(), tx, runnerID, limit, time.Now(), LeaseDuration)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestExperimentCapHoldsUnderConcurrentClaims(t *testing.T) {
	pool := dbtest.Fresh(t)
	_, expID := queueTrials(t, pool, 50, 12)
	setMaxConcurrency(t, pool, expID, 4)
	var total atomic.Int64
	var wg sync.WaitGroup
	for r := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
				got, err := Claim(context.Background(), tx, fmt.Sprintf("r%d", r), 3, time.Now(), LeaseDuration)
				total.Add(int64(len(got)))
				return err
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if total.Load() != 4 {
		t.Fatalf("8 runners claimed %d trials of an experiment capped at 4", total.Load())
	}

	// Running trials count as well as leased ones, and a finished one makes
	// room for exactly one more.
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE trials SET status = 'running' WHERE status = 'leased'`); err != nil {
		t.Fatal(err)
	}
	if got := claimIn(t, pool, "r", 20); len(got) != 0 {
		t.Fatalf("claimed %d with 4 of 4 running", len(got))
	}
	if _, err := pool.Exec(ctx, `UPDATE trials SET status = 'succeeded'
		WHERE id = (SELECT id FROM trials WHERE status = 'running' LIMIT 1)`); err != nil {
		t.Fatal(err)
	}
	if got := claimIn(t, pool, "r", 20); len(got) != 1 {
		t.Fatalf("claimed %d after one of 4 finished, want 1", len(got))
	}
}

func TestExperimentCapLeavesRoomForTheTenantsOtherExperiments(t *testing.T) {
	pool := dbtest.Fresh(t)
	ctx := context.Background()
	tenantID, capped := queueTrials(t, pool, 7, 20)
	setMaxConcurrency(t, pool, capped, 2)
	// A second, uncapped experiment of the same tenant, queued later.
	var other uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO experiments (tenant_id, name, spec, spec_hash, task_set_id)
		SELECT tenant_id, 'other', '{"limits": {"max_concurrency": null}}', 'h', task_set_id FROM experiments WHERE id = $1
		RETURNING id`, capped).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO trials (tenant_id, experiment_id, task_id, agent_name, runtime_name, model, fingerprint, plan, seed, queued_at)
		SELECT tenant_id, $2, task_id, 'a', 'r', 'm', 'f', '{}', seed, queued_at + interval '1 hour'
		FROM trials WHERE tenant_id = $1`, tenantID, other); err != nil {
		t.Fatal(err)
	}
	per := map[uuid.UUID]int{}
	for _, trial := range claimIn(t, pool, "r", 20) {
		per[trial.ExperimentID]++
	}
	// The tenant's own cap (7) still holds over both.
	if per[capped] != 2 || per[other] != 5 {
		t.Fatalf("claimed %d of the capped experiment and %d of the other, want 2 and 5", per[capped], per[other])
	}
}

func TestReaperCancelsWhatWasCancelledAndFinishesTheExperiment(t *testing.T) {
	pool := dbtest.Fresh(t)
	ctx := context.Background()
	_, expID := queueTrials(t, pool, 10, 1)
	now := time.Now()
	var claimed int
	_ = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		got, err := Claim(ctx, tx, "r1", 1, now, LeaseDuration)
		claimed = len(got)
		return err
	})
	if claimed != 1 {
		t.Fatalf("claimed %d", claimed)
	}
	if _, err := pool.Exec(ctx, `UPDATE trials SET cancel_requested = true`); err != nil {
		t.Fatal(err)
	}
	if n, err := ReapExpired(ctx, pool, now.Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("reaped %d, %v", n, err)
	}
	var trialStatus, expStatus string
	_ = pool.QueryRow(ctx, `SELECT status FROM trials`).Scan(&trialStatus)
	_ = pool.QueryRow(ctx, `SELECT status FROM experiments WHERE id = $1`, expID).Scan(&expStatus)
	if trialStatus != "cancelled" || expStatus != "finished" {
		t.Fatalf("trial %s, experiment %s", trialStatus, expStatus)
	}
}

func TestConcurrentReapersReapEachTrialOnce(t *testing.T) {
	pool := dbtest.Fresh(t)
	ctx := context.Background()
	queueTrials(t, pool, 100, 50)
	now := time.Now()
	_ = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := Claim(ctx, tx, "dead", 50, now, LeaseDuration)
		return err
	})
	var mu sync.Mutex
	var total int64
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := ReapExpired(ctx, pool, now.Add(time.Hour))
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			total += n
			mu.Unlock()
		}()
	}
	wg.Wait()
	var attempts int
	_ = pool.QueryRow(ctx, `SELECT max(attempts) FROM trials`).Scan(&attempts)
	if total != 50 || attempts != 1 {
		t.Fatalf("reaped %d (want 50), max attempts %d", total, attempts)
	}
}
