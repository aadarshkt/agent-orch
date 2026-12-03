package experiments

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

func helloSpec(t *testing.T, runtime string) *config.ExperimentSpec {
	t.Helper()
	spec, err := config.ParseExperiment(map[string]any{
		"name":     "hello",
		"runtimes": []any{map[string]any{"name": "test-agent", "image": "img:1"}},
		"tasks":    map[string]any{"source": "dir", "path": "./tasks"},
		"agents":   []any{map[string]any{"name": "fake", "runtime": runtime, "models": []any{"a", "b"}}},
		"seeds":    2,
	}, "spec")
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

var helloTasks = []config.TaskSpec{
	{ID: "greet-fail", Prompt: "p", Check: []string{"false"}},
	{ID: "greet", Prompt: "p", Check: []string{"true"}},
}

func newTenant(t *testing.T, pool *pgxpool.Pool) tenancy.Principal {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(context.Background(), `INSERT INTO tenants (slug, name) VALUES ($1, $1) RETURNING id`,
		"t-"+uuid.NewString()[:8]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return tenancy.Principal{TenantID: id, Role: "owner"}
}

func submit(t *testing.T, pool *pgxpool.Pool, p tenancy.Principal, spec *config.ExperimentSpec) (db.Experiment, error) {
	t.Helper()
	var exp db.Experiment
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		exp, err = Submit(context.Background(), tx, p, spec, helloTasks)
		return err
	})
	return exp, err
}

func TestSubmitQueuesEveryTrialInPlanOrder(t *testing.T) {
	pool := dbtest.Fresh(t)
	p := newTenant(t, pool)
	exp, err := submit(t, pool, p, helloSpec(t, "test-agent"))
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := pool.Query(context.Background(), `SELECT t.status, k.external_id, t.model, t.seed
		FROM trials t JOIN tasks k ON k.id = t.task_id WHERE t.experiment_id = $1 ORDER BY t.queued_at`, exp.ID)
	type row struct {
		Status, Task, Model string
		Seed                int
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 8 {
		t.Fatalf("%d trials, want 8", len(got))
	}
	if got[0] != (row{"queued", "greet", "a", 0}) || got[7] != (row{"queued", "greet-fail", "b", 1}) {
		t.Fatalf("order: first %+v, last %+v", got[0], got[7])
	}
}

func TestSameTasksReuseTheTaskSet(t *testing.T) {
	pool := dbtest.Fresh(t)
	p := newTenant(t, pool)
	a, err := submit(t, pool, p, helloSpec(t, "test-agent"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := submit(t, pool, p, helloSpec(t, "test-agent"))
	if err != nil {
		t.Fatal(err)
	}
	if a.TaskSetID != b.TaskSetID {
		t.Fatal("the same tasks must land in the same task set")
	}
	var n int
	_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM tasks`).Scan(&n)
	if n != 2 {
		t.Fatalf("%d task rows, want 2", n)
	}
}

func TestSubmitFailureLeavesNothingBehind(t *testing.T) {
	pool := dbtest.Fresh(t)
	p := newTenant(t, pool)
	_, err := submit(t, pool, p, helloSpec(t, "missing"))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
	var n int
	_ = pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM experiments) + (SELECT count(*) FROM task_sets) + (SELECT count(*) FROM runtimes)`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows left behind by a failed submission", n)
	}
}
