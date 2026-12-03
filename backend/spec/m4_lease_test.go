package spec

// Milestone 4: leases on Postgres. BUILD_GUIDE steps 5 and 11.
//
// Needs a disposable database; see internal/db/dbtest:
//
//	docker run -d --name orch-test-pg -e POSTGRES_PASSWORD=pg -p 5434:5432 postgres:16
//	export TEST_DATABASE_URL='postgres://postgres:pg@localhost:5434/postgres?sslmode=disable'

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
	"github.com/aadarshkt/agent-orch/backend/internal/runner"
	"github.com/aadarshkt/agent-orch/backend/internal/spectest"
)

var (
	ctx = context.Background()
	now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
)

type fixtureTenant struct {
	id, experimentID, taskID uuid.UUID
}

func makeTenant(t *testing.T, pool *pgxpool.Pool, slug string, maxConcurrent int) fixtureTenant {
	t.Helper()
	var f fixtureTenant
	var taskSetID uuid.UUID
	scan := func(dest *uuid.UUID, sql string, args ...any) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	scan(&f.id, `INSERT INTO tenants (slug, name, max_concurrent_trials) VALUES ($1, $1, $2) RETURNING id`, slug, maxConcurrent)
	scan(&taskSetID, `INSERT INTO task_sets (tenant_id, name, version) VALUES ($1, 'ts', 'v') RETURNING id`, f.id)
	scan(&f.taskID, `INSERT INTO tasks (tenant_id, task_set_id, external_id, spec, spec_hash)
		VALUES ($1, $2, 't', '{}', 'h') RETURNING id`, f.id, taskSetID)
	scan(&f.experimentID, `INSERT INTO experiments (tenant_id, name, spec, spec_hash, task_set_id)
		VALUES ($1, 'e', '{}', 'h', $2) RETURNING id`, f.id, taskSetID)
	return f
}

// queue adds n trials, queued one second apart from start.
func queue(t *testing.T, pool *pgxpool.Pool, f fixtureTenant, n, priority int, start time.Time) []uuid.UUID {
	t.Helper()
	ids := make([]uuid.UUID, n)
	for i := range n {
		err := pool.QueryRow(ctx, `INSERT INTO trials
			(tenant_id, experiment_id, task_id, agent_name, runtime_name, model, seed, fingerprint, plan, priority, queued_at)
			VALUES ($1, $2, $3, 'a', 'r', 'm', $4, $5, '{}', $6, $7) RETURNING id`,
			f.id, f.experimentID, f.taskID, i, uuid.NewString(), priority, start.Add(time.Duration(i)*time.Second),
		).Scan(&ids[i])
		if err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

// claim runs runner.Claim in its own transaction.
func claim(t *testing.T, pool *pgxpool.Pool, runnerID string, limit int, at time.Time) []db.Trial {
	t.Helper()
	var got []db.Trial
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		got, err = runner.Claim(ctx, tx, runnerID, limit, at, runner.LeaseDuration)
		return err
	})
	spectest.Must(t, err)
	return got
}

func trialByID(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) db.Trial {
	t.Helper()
	rows, _ := pool.Query(ctx, `SELECT * FROM trials WHERE id = $1`, id)
	trial, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Trial])
	if err != nil {
		t.Fatal(err)
	}
	return trial
}

func TestClaimSetsLeaseFields(t *testing.T) {
	pool := dbtest.Fresh(t)
	queue(t, pool, makeTenant(t, pool, "a", 50), 5, 0, now.Add(-time.Hour))
	got := claim(t, pool, "runner-1", 3, now)
	if len(got) != 3 {
		t.Fatalf("claimed %d, want 3", len(got))
	}
	for _, trial := range got {
		if trial.Status != "leased" || trial.LeaseOwner == nil || *trial.LeaseOwner != "runner-1" || trial.Attempts != 1 {
			t.Fatalf("trial = %+v", trial)
		}
		if trial.LeaseExpiresAt == nil || !trial.LeaseExpiresAt.After(now) {
			t.Fatalf("lease expires at %v", trial.LeaseExpiresAt)
		}
	}
}

func TestConcurrentClaimsNeverOverlap(t *testing.T) {
	pool := dbtest.Fresh(t)
	queue(t, pool, makeTenant(t, pool, "a", 1000), 200, 0, now.Add(-time.Hour))

	var mu sync.Mutex
	var all []uuid.UUID
	var firstErr error
	var wg sync.WaitGroup
	for r := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					got, err := runner.Claim(ctx, tx, fmt.Sprintf("r%d", r), 5, now, runner.LeaseDuration)
					mu.Lock()
					defer mu.Unlock()
					for _, trial := range got {
						all = append(all, trial.ID)
					}
					return err
				})
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	spectest.Must(t, firstErr)

	seen := map[uuid.UUID]bool{}
	for _, id := range all {
		if seen[id] {
			t.Fatalf("trial %s was claimed twice", id)
		}
		seen[id] = true
	}
	if len(seen) != 200 {
		t.Fatalf("claimed %d distinct trials, want 200", len(seen))
	}
}

func TestTenantConcurrencyCap(t *testing.T) {
	spectest.Pending(t, "step 11: tenant caps and fairness in Claim")
	pool := dbtest.Fresh(t)
	queue(t, pool, makeTenant(t, pool, "a", 3), 10, 0, now.Add(-time.Hour))
	if got := claim(t, pool, "r1", 10, now); len(got) != 3 {
		t.Fatalf("claimed %d, want the tenant's cap of 3", len(got))
	}
	if got := claim(t, pool, "r2", 10, now); len(got) != 0 {
		t.Fatalf("claimed %d more past the cap", len(got))
	}
}

func TestFairAcrossTenants(t *testing.T) {
	spectest.Pending(t, "step 11: tenant caps and fairness in Claim")
	pool := dbtest.Fresh(t)
	queue(t, pool, makeTenant(t, pool, "big", 50), 100, 0, now.Add(-24*time.Hour))
	small := makeTenant(t, pool, "small", 50)
	queue(t, pool, small, 1, 0, now.Add(-time.Hour))
	got := claim(t, pool, "r1", 2, now)
	for _, trial := range got {
		if trial.TenantID == small.id {
			return
		}
	}
	t.Fatal("the small tenant's one trial was starved by the big tenant's backlog")
}

func TestPriorityThenAge(t *testing.T) {
	pool := dbtest.Fresh(t)
	f := makeTenant(t, pool, "a", 50)
	old := queue(t, pool, f, 2, 0, now.Add(-time.Hour))
	urgent := queue(t, pool, f, 1, 10, now)
	got := claim(t, pool, "r1", 2, now)
	if len(got) != 2 || got[0].ID != urgent[0] || got[1].ID != old[0] {
		t.Fatalf("claimed %v, want [urgent, oldest]", got)
	}
}

func TestRenewReportsLostAndCancelled(t *testing.T) {
	pool := dbtest.Fresh(t)
	queue(t, pool, makeTenant(t, pool, "a", 50), 3, 0, now.Add(-time.Hour))
	got := claim(t, pool, "r1", 3, now)
	if len(got) != 3 {
		t.Fatalf("claimed %d", len(got))
	}
	a, b, c := got[0].ID, got[1].ID, got[2].ID
	if _, err := pool.Exec(ctx, `UPDATE trials SET cancel_requested = true WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE trials SET lease_owner = 'someone-else' WHERE id = $1`, c); err != nil {
		t.Fatal(err)
	}
	lost, err := runner.Renew(ctx, pool, "r1", []uuid.UUID{a, b, c}, now, runner.LeaseDuration)
	spectest.Must(t, err)
	if len(lost) != 2 || !(lost[0] == b && lost[1] == c || lost[0] == c && lost[1] == b) {
		t.Fatalf("lost = %v, want {%s, %s}", lost, b, c)
	}
}

func TestLateCompletionFromAZombieIsDropped(t *testing.T) {
	pool := dbtest.Fresh(t)
	queue(t, pool, makeTenant(t, pool, "a", 50), 1, 0, now.Add(-time.Hour))
	first := claim(t, pool, "r1", 1, now)
	if len(first) != 1 {
		t.Fatalf("claimed %d", len(first))
	}
	later := now.Add(time.Hour)
	reaped, err := runner.ReapExpired(ctx, pool, later)
	spectest.Must(t, err)
	if reaped != 1 {
		t.Fatalf("reaped %d, want 1", reaped)
	}
	second := claim(t, pool, "r2", 1, later)
	if len(second) != 1 || second[0].ID != first[0].ID {
		t.Fatalf("the reaped trial should be claimable again, got %v", second)
	}

	ok, err := runner.Complete(ctx, pool, "r1", first[0].ID, runner.Outcome{Status: "succeeded"}, later)
	spectest.Must(t, err)
	if ok {
		t.Fatal("the zombie's late result must be dropped")
	}
	ok, err = runner.Complete(ctx, pool, "r2", second[0].ID, runner.Outcome{Status: "failed", FailureKind: "agent"}, later)
	spectest.Must(t, err)
	if !ok {
		t.Fatal("the lease holder's result must be recorded")
	}
	final := trialByID(t, pool, first[0].ID)
	if final.Status != "failed" || final.FailureKind == nil || *final.FailureKind != "agent" || final.Attempts != 2 {
		t.Fatalf("final = %s / %v / attempts %d", final.Status, final.FailureKind, final.Attempts)
	}
}

func TestReaperGivesUpAfterMaxAttempts(t *testing.T) {
	pool := dbtest.Fresh(t)
	ids := queue(t, pool, makeTenant(t, pool, "a", 50), 1, 0, now.Add(-time.Hour))
	if _, err := pool.Exec(ctx, `UPDATE trials SET max_attempts = 2 WHERE id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	at := now
	for range 2 {
		if got := claim(t, pool, "r1", 1, at); len(got) != 1 {
			t.Fatalf("claimed %d", len(got))
		}
		at = at.Add(time.Hour)
		_, err := runner.ReapExpired(ctx, pool, at)
		spectest.Must(t, err)
	}
	final := trialByID(t, pool, ids[0])
	if final.Status != "failed" || final.FailureKind == nil || *final.FailureKind != "infra" {
		t.Fatalf("final = %s / %v", final.Status, final.FailureKind)
	}
}
