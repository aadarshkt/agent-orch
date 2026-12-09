package hunt

// Database tests for the hunt pipeline. The runner is simulated: trials are
// finished directly with the grades the real graders would have written, so
// these tests need Postgres (TEST_DATABASE_URL) but not Docker.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

var ctx = context.Background()

func newTenant(t *testing.T, pool *pgxpool.Pool) tenancy.Principal {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ($1, $1) RETURNING id`,
		"t-"+uuid.NewString()[:8]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return tenancy.Principal{TenantID: id, Role: "owner"}
}

// toySpec is the toy hunt, with the repo as a URL so it parses without the
// built fixture.
func toySpec(t *testing.T, edit func(map[string]any)) *config.HuntSpec {
	t.Helper()
	raw, err := os.ReadFile("../../examples/hunts/toy/hunt.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data, err := yamlToPlain(raw)
	if err != nil {
		t.Fatal(err)
	}
	data["target"].(map[string]any)["repo"] = "https://example.invalid/toy.git"
	if edit != nil {
		edit(data)
	}
	spec, err := config.ParseHunt(data, "toy")
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func submitHunt(t *testing.T, pool *pgxpool.Pool, p tenancy.Principal, spec *config.HuntSpec) db.Hunt {
	t.Helper()
	var h db.Hunt
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		h, err = Submit(ctx, tx, p, spec)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func loadHunt(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) db.Hunt {
	t.Helper()
	rows, _ := pool.Query(ctx, `SELECT * FROM hunts WHERE id = $1`, id)
	h, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Hunt])
	if err != nil {
		t.Fatal(err)
	}
	return h
}

type trialInfo struct {
	ID    uuid.UUID
	Task  string
	Model string
	Spec  config.TaskSpec
}

func trialsOf(t *testing.T, pool *pgxpool.Pool, experimentID uuid.UUID) []trialInfo {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT t.id, k.external_id, t.model, k.spec FROM trials t
		JOIN tasks k ON k.id = t.task_id WHERE t.experiment_id = $1 ORDER BY t.queued_at`, experimentID)
	if err != nil {
		t.Fatal(err)
	}
	var out []trialInfo
	for rows.Next() {
		var ti trialInfo
		var spec []byte
		if err := rows.Scan(&ti.ID, &ti.Task, &ti.Model, &spec); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(spec, &ti.Spec); err != nil {
			t.Fatal(err)
		}
		out = append(out, ti)
	}
	return out
}

// finishTrial ends a trial as the runner would: a status, a cost, and the
// grades (grader name -> passed, details).
func finishTrial(t *testing.T, pool *pgxpool.Pool, trialID uuid.UUID, status, failureKind string, cost float64, grades map[string]gradeRow) {
	t.Helper()
	_, err := pool.Exec(ctx, `UPDATE trials SET status = $2, failure_kind = NULLIF($3, ''), cost_usd = $4,
		finished_at = now() WHERE id = $1`, trialID, status, failureKind, cost)
	if err != nil {
		t.Fatal(err)
	}
	for name, g := range grades {
		details, _ := json.Marshal(g.details)
		_, err := pool.Exec(ctx, `INSERT INTO grades (tenant_id, trial_id, grader, passed, details)
			SELECT tenant_id, id, $2, $3, $4 FROM trials WHERE id = $1`, trialID, name, g.passed, details)
		if err != nil {
			t.Fatal(err)
		}
	}
}

type gradeRow struct {
	passed  *bool
	details any
}

func finishExperiment(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE experiments SET status = 'finished', finished_at = now() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

// fakeHunterGrades are the findings grades the fake hunter's canned output
// earns, by focus, parsed against the real toy source.
func fakeHunterGrades(t *testing.T) map[string]gradeRow {
	t.Helper()
	script, err := os.ReadFile("../../docker/fake-hunter/run.sh")
	if err != nil {
		t.Fatal(err)
	}
	focuses := []string{"parser-memory", "cli-input", "integer-math"}
	blocks := strings.Split(string(script), "<<'JSON'\n")[1:]
	out := map[string]gradeRow{}
	for i, block := range blocks {
		body, _, _ := strings.Cut(block, "\nJSON\n")
		found, rejected, err := ParseFindings([]byte(body), DirRepo{Root: "../../examples/hunts/toy/target"})
		if err != nil {
			t.Fatal(err)
		}
		out[focuses[i]] = gradeRow{passed: ptr(true), details: map[string]any{"findings": found, "rejected": rejected}}
	}
	return out
}

func ptr[T any](v T) *T { return &v }

// runHuntPhase finishes every hunt trial with the fake hunter's grades.
func runHuntPhase(t *testing.T, pool *pgxpool.Pool, h db.Hunt) {
	t.Helper()
	grades := fakeHunterGrades(t)
	for _, tr := range trialsOf(t, pool, *h.HuntExperimentID) {
		finishTrial(t, pool, tr.ID, "succeeded", "", 0.01, map[string]gradeRow{FindingsGrader: grades[tr.Task]})
	}
	finishExperiment(t, pool, *h.HuntExperimentID)
}

func TestSubmitQueuesTheHuntExperiment(t *testing.T) {
	pool := dbtest.Fresh(t)
	p := newTenant(t, pool)
	h := submitHunt(t, pool, p, toySpec(t, nil))
	if h.Phase != PhaseHunting || h.HuntExperimentID == nil {
		t.Fatalf("hunt: %+v", h)
	}
	trials := trialsOf(t, pool, *h.HuntExperimentID)
	if len(trials) != 6 { // 3 focuses x 2 models
		t.Fatalf("want 6 hunt trials, got %d", len(trials))
	}
	task := trials[0].Spec
	if task.Repo == nil || !task.Repo.Isolated || task.Repo.Ref != "d37022425940aaa977d86278103ef2945a36aef5" {
		t.Fatalf("hunt tasks must check out the target, isolated: %+v", task.Repo)
	}
	if !strings.Contains(task.Prompt, "findings.json") || task.Metadata["focus"] == nil {
		t.Fatalf("task: %+v", task)
	}
	// Nothing the agent can read names the fix.
	staged, _ := json.Marshal(task)
	if strings.Contains(string(staged), "bb08cbf") || strings.Contains(string(staged), "target-toy:fixed") {
		t.Fatal("a hunt task leaks the benchmark's fix")
	}
}

func TestReconcilerWaitsForTheExperiment(t *testing.T) {
	pool := dbtest.Fresh(t)
	h := submitHunt(t, pool, newTenant(t, pool), toySpec(t, nil))
	r := &Reconciler{DB: pool}
	if moved, err := r.Tick(ctx); err != nil || moved != 0 {
		t.Fatalf("moved=%d err=%v while trials are queued", moved, err)
	}
	if got := loadHunt(t, pool, h.ID); got.Phase != PhaseHunting {
		t.Fatalf("phase %s", got.Phase)
	}
}

func TestIngestStoresFindingsOnce(t *testing.T) {
	pool := dbtest.Fresh(t)
	h := submitHunt(t, pool, newTenant(t, pool), toySpec(t, nil))
	runHuntPhase(t, pool, h)

	// Ingest twice in a row: the second stores nothing new.
	for i, want := range []int{10, 0} { // 6 trials: 2 models x (2 + 1 + 2) kept findings
		var stored int
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			stored, err = ingest(ctx, tx, loadHunt(t, pool, h.ID))
			return err
		})
		if err != nil || stored != want {
			t.Fatalf("ingest %d: stored %d (want %d), err %v", i, stored, want, err)
		}
	}
	var real, decoy int
	_ = pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE file = 'src/record.c'), count(*) FILTER (WHERE file = 'src/name.c')
		FROM findings WHERE hunt_id = $1`, h.ID).Scan(&real, &decoy)
	if real != 6 || decoy != 4 {
		t.Fatalf("real=%d decoy=%d", real, decoy)
	}
}

func TestCancelledExperimentCancelsTheHunt(t *testing.T) {
	pool := dbtest.Fresh(t)
	p := newTenant(t, pool)
	h := submitHunt(t, pool, p, toySpec(t, nil))
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return Cancel(ctx, tx, p, h.ID) })
	if err != nil {
		t.Fatal(err)
	}
	if got := loadHunt(t, pool, h.ID); got.Phase != PhaseCancelled {
		t.Fatalf("phase %s", got.Phase)
	}
	var queued int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM trials WHERE experiment_id = $1 AND status = 'queued'`,
		*h.HuntExperimentID).Scan(&queued)
	if queued != 0 {
		t.Fatalf("%d trials still queued", queued)
	}
}

func TestHuntPhaseEndsInTwoIssues(t *testing.T) {
	pool := dbtest.Fresh(t)
	h := submitHunt(t, pool, newTenant(t, pool), toySpec(t, nil))
	runHuntPhase(t, pool, h)
	if moved, err := (&Reconciler{DB: pool}).Tick(ctx); err != nil || moved != 1 {
		t.Fatalf("moved=%d err=%v", moved, err)
	}
	issues, err := huntIssues(ctx, pool, h.ID)
	if err != nil || len(issues) != 2 {
		t.Fatalf("issues=%+v err=%v", issues, err)
	}
	if issues[0].File != "src/record.c" || issues[0].HunterCount != 6 || issues[1].File != "src/name.c" {
		t.Fatalf("issues: %+v", issues)
	}
	var unlinked int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM findings WHERE hunt_id = $1 AND issue_id IS NULL`, h.ID).Scan(&unlinked)
	if unlinked != 0 {
		t.Fatalf("%d findings without an issue", unlinked)
	}
}
