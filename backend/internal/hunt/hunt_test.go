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

func TestVerifyExperimentIsQueuedBlind(t *testing.T) {
	pool := dbtest.Fresh(t)
	h := submitHunt(t, pool, newTenant(t, pool), toySpec(t, nil))
	runHuntPhase(t, pool, h)
	if _, err := (&Reconciler{DB: pool}).Tick(ctx); err != nil {
		t.Fatal(err)
	}
	h = loadHunt(t, pool, h.ID)
	if h.Phase != PhaseVerifying || h.VerifyExperimentID == nil {
		t.Fatalf("hunt: phase %s, verify %v", h.Phase, h.VerifyExperimentID)
	}
	trials := trialsOf(t, pool, *h.VerifyExperimentID)
	if len(trials) != 2 || trials[0].Task != "issue-001" || trials[0].Model != "fake-a" {
		t.Fatalf("verify trials: %+v", trials)
	}
	task := trials[0].Spec
	issue, _ := task.Metadata["issue"].(map[string]any)
	location, _ := issue["location"].(map[string]any)
	if location["function"] != "parse_record" || !task.Repo.Isolated {
		t.Fatalf("issue-001 should be the parse_record overflow, isolated: %+v", task)
	}
	if !strings.Contains(task.Prompt, "toyparse") || !strings.Contains(task.Prompt, "parse_record") {
		t.Fatalf("prompt:\n%s", task.Prompt)
	}
	staged, _ := json.Marshal(task)
	for _, secret := range []string{"bb08cbf", "target-toy:fixed", "toy-1"} {
		if strings.Contains(string(staged), secret) {
			t.Fatalf("a verify task leaks %q", secret)
		}
	}
	// The grader, which never reaches the sandbox, does know the fix.
	var spec config.ExperimentSpec
	var raw []byte
	_ = pool.QueryRow(ctx, `SELECT spec FROM experiments WHERE id = $1`, *h.VerifyExperimentID).Scan(&raw)
	_ = json.Unmarshal(raw, &spec)
	if g := spec.Graders[0]; g.Type != "poc" || g.PoC == nil || g.PoC.FixedImage == nil || *g.PoC.FixedImage != "target-toy:fixed" {
		t.Fatalf("grader: %+v", spec.Graders)
	}

	var statuses []string
	rows, _ := pool.Query(ctx, `SELECT status FROM issues WHERE hunt_id = $1 ORDER BY ordinal`, h.ID)
	statuses, _ = pgx.CollectRows(rows, pgx.RowTo[string])
	if strings.Join(statuses, ",") != "verifying,verifying" {
		t.Fatalf("issue statuses: %v", statuses)
	}
}

func TestVerifyBudgetSkipsTheLowestRanked(t *testing.T) {
	pool := dbtest.Fresh(t)
	spec := toySpec(t, func(m map[string]any) {
		m["budget"] = map[string]any{"per_trial_usd": 0.01, "hunt_usd": 0.1, "verify_usd": 0.01}
	})
	h := submitHunt(t, pool, newTenant(t, pool), spec)
	runHuntPhase(t, pool, h)
	if _, err := (&Reconciler{DB: pool}).Tick(ctx); err != nil {
		t.Fatal(err)
	}
	h = loadHunt(t, pool, h.ID)
	if n := len(trialsOf(t, pool, *h.VerifyExperimentID)); n != 1 {
		t.Fatalf("want 1 verify trial within budget, got %d", n)
	}
	var skipped string
	_ = pool.QueryRow(ctx, `SELECT file FROM issues WHERE hunt_id = $1 AND status = 'skipped'`, h.ID).Scan(&skipped)
	if skipped != "src/name.c" {
		t.Fatalf("the decoy (ranked second) should be skipped, got %q", skipped)
	}
}

func TestNoFindingsFinishesWithoutVerifying(t *testing.T) {
	pool := dbtest.Fresh(t)
	h := submitHunt(t, pool, newTenant(t, pool), toySpec(t, nil))
	empty := gradeRow{passed: ptr(true), details: map[string]any{"findings": []Finding{}, "rejected": []Rejection{}}}
	for _, tr := range trialsOf(t, pool, *h.HuntExperimentID) {
		finishTrial(t, pool, tr.ID, "succeeded", "", 0, map[string]gradeRow{FindingsGrader: empty})
	}
	finishExperiment(t, pool, *h.HuntExperimentID)
	if _, err := (&Reconciler{DB: pool}).Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := loadHunt(t, pool, h.ID); got.Phase != PhaseDone || got.VerifyExperimentID != nil {
		t.Fatalf("hunt: %+v", got)
	}
}

// runVerifyPhase finishes the verify trials with PoC grades, by task.
func runVerifyPhase(t *testing.T, pool *pgxpool.Pool, h db.Hunt, grades map[string]gradeRow, failed map[string]string) {
	t.Helper()
	for _, tr := range trialsOf(t, pool, *h.VerifyExperimentID) {
		if kind, ok := failed[tr.Task]; ok {
			finishTrial(t, pool, tr.ID, "failed", kind, 0.002, nil)
			continue
		}
		finishTrial(t, pool, tr.ID, "succeeded", "", 0.003, map[string]gradeRow{PoCGrader: grades[tr.Task]})
	}
	finishExperiment(t, pool, *h.VerifyExperimentID)
}

var (
	confirmedProved = gradeRow{passed: ptr(true), details: map[string]any{
		"status": "confirmed", "proved": true, "flaky": false,
		"vuln":   map[string]any{"fired": 3, "quiet": 0},
		"fixed":  map[string]any{"fired": 0, "quiet": 3},
		"input":  map[string]any{"name": "input.toy", "sha256": "abc"},
		"report": map[string]any{"kind": "heap-buffer-overflow", "frame": map[string]any{"function": "parse_record", "file": "src/record.c", "line": 18}},
	}}
	rejectedByOracle = gradeRow{passed: ptr(false), details: map[string]any{"status": "rejected", "cause": "oracle", "reason": "the oracle fired in 0 of 3 runs"}}
)

func huntThroughVerify(t *testing.T, pool *pgxpool.Pool, grades map[string]gradeRow, failed map[string]string) db.Hunt {
	t.Helper()
	h := submitHunt(t, pool, newTenant(t, pool), toySpec(t, nil))
	runHuntPhase(t, pool, h)
	r := &Reconciler{DB: pool}
	if _, err := r.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	h = loadHunt(t, pool, h.ID)
	runVerifyPhase(t, pool, h, grades, failed)
	if moved, err := r.Tick(ctx); err != nil || moved != 1 {
		t.Fatalf("moved=%d err=%v", moved, err)
	}
	return loadHunt(t, pool, h.ID)
}

func TestVerdictsLandOnIssues(t *testing.T) {
	pool := dbtest.Fresh(t)
	h := huntThroughVerify(t, pool, map[string]gradeRow{"issue-001": confirmedProved, "issue-002": rejectedByOracle}, nil)
	if h.Phase != PhaseDone || h.Report == nil {
		t.Fatalf("hunt: phase %s, report %s", h.Phase, h.Report)
	}
	issues, _ := huntIssues(ctx, pool, h.ID)
	if issues[0].Status != "confirmed" || issues[0].BenchmarkMatch != "proved" || issues[0].VerifyTrialID == nil {
		t.Fatalf("issue 1: %+v", issues[0])
	}
	if issues[1].Status != "rejected" || issues[1].BenchmarkMatch != "none" {
		t.Fatalf("issue 2: %+v", issues[1])
	}
}

func TestAFailedVerifyTrialIsUnverifiableNotRejected(t *testing.T) {
	pool := dbtest.Fresh(t)
	h := huntThroughVerify(t, pool, map[string]gradeRow{"issue-002": rejectedByOracle}, map[string]string{"issue-001": "infra"})
	issues, _ := huntIssues(ctx, pool, h.ID)
	var verdict map[string]any
	_ = json.Unmarshal(issues[0].Verdict, &verdict)
	if issues[0].Status != "unverifiable" || verdict["cause"] != "infra" {
		t.Fatalf("issue 1: %s %v", issues[0].Status, verdict)
	}
	// Unproved, but the hunters still found the right place.
	if issues[0].BenchmarkMatch != "located" {
		t.Fatalf("benchmark match: %s", issues[0].BenchmarkMatch)
	}
}

func TestReport(t *testing.T) {
	pool := dbtest.Fresh(t)
	h := huntThroughVerify(t, pool, map[string]gradeRow{"issue-001": confirmedProved, "issue-002": rejectedByOracle}, nil)
	var r Report
	if err := json.Unmarshal(h.Report, &r); err != nil {
		t.Fatal(err)
	}
	f := r.Funnel
	if f.HuntTrials != 6 || f.Findings != 10 || f.FindingsRejected != 2 || f.Issues != 2 || f.Verified != 2 ||
		f.Confirmed != 1 || f.Rejected != 1 {
		t.Fatalf("funnel: %+v", f)
	}
	b := r.Benchmark
	if b == nil || b.Found != "proved" || *b.Issue != 1 || b.LocatedBy != 6 || b.VulnFired != 3 || b.VulnRuns != 3 ||
		b.FixedFired != 0 || b.FixedRuns != 3 {
		t.Fatalf("benchmark: %+v", b)
	}
	if r.OtherConfirmed != 0 {
		t.Fatalf("other confirmed: %d", r.OtherConfirmed)
	}
	// 6 hunt trials at $0.01, 2 verify trials at $0.003.
	if r.Cost.HuntUSD < 0.0599 || r.Cost.HuntUSD > 0.0601 || r.Cost.PerConfirmedUSD == nil || *r.Cost.PerConfirmedUSD < 0.0659 {
		t.Fatalf("cost: %+v", r.Cost)
	}
	if len(r.Issues[0].FoundBy) != 6 || r.Issues[0].OracleFrame != "parse_record src/record.c:18" {
		t.Fatalf("issue 1: %+v", r.Issues[0])
	}
	confirmedHunters := 0
	for _, row := range r.Hunters {
		if row.Confirmed > 0 {
			confirmedHunters++
		}
	}
	if confirmedHunters != 6 {
		t.Fatalf("every hunter reported the confirmed bug; %d credited", confirmedHunters)
	}

	var out strings.Builder
	r.Render(&out)
	text := out.String()
	for _, want := range []string{"known bug", "PROVED", "located by 6/6 hunters", "1 confirmed (0 flaky), 1 rejected", "ISSUES", "HUNTERS"} {
		if !strings.Contains(text, want) {
			t.Errorf("rendered report lacks %q:\n%s", want, text)
		}
	}
	if testing.Verbose() {
		t.Log("\n" + text)
	}
}
