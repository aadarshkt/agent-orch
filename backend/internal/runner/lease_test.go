package runner

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
