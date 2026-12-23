package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
	"github.com/aadarshkt/agent-orch/backend/internal/experiments"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
	"github.com/aadarshkt/agent-orch/backend/internal/storage"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// fakeSandbox runs "commands" in Go: the agent writes out/answer.txt, and
// a check passes when the answer contains its last argument.
type fakeSandbox struct {
	sandbox.Workspace
	p *fakeProvider
}

func (f *fakeSandbox) Run(ctx context.Context, command []string, timeout time.Duration, onOutput func(string)) (sandbox.Result, error) {
	f.p.mu.Lock()
	f.p.commands = append(f.p.commands, command)
	f.p.mu.Unlock()
	if len(command) > 0 && command[0] == "check" {
		answer, _ := os.ReadFile(filepath.Join(f.Root, "out", "answer.txt"))
		if strings.Contains(string(answer), command[len(command)-1]) {
			return sandbox.Result{ExitCode: 0, Output: "ok"}, nil
		}
		return sandbox.Result{ExitCode: 1, Output: "no match"}, nil
	}
	if f.p.agentBlocks {
		<-ctx.Done()
		return sandbox.Result{}, ctx.Err()
	}
	time.Sleep(f.p.agentDelay)
	if onOutput != nil {
		onOutput("hello from the agent")
	}
	if err := os.WriteFile(filepath.Join(f.Root, "out", "answer.txt"), []byte("hello"), 0o644); err != nil {
		return sandbox.Result{}, err
	}
	if err := os.MkdirAll(filepath.Join(f.Root, harnessDir), 0o755); err != nil {
		return sandbox.Result{}, err
	}
	if err := os.WriteFile(filepath.Join(f.Root, harnessDir, "transcript.jsonl"), []byte("{}"), 0o644); err != nil {
		return sandbox.Result{}, err
	}
	return sandbox.Result{ExitCode: f.p.agentExit}, nil
}

func (f *fakeSandbox) Purge(context.Context) error { return os.RemoveAll(f.Root) }

func (f *fakeSandbox) Destroy(context.Context) error {
	f.p.mu.Lock()
	f.p.destroyed++
	f.p.mu.Unlock()
	return nil
}

type fakeProvider struct {
	mu          sync.Mutex
	agentExit   int
	agentBlocks bool
	agentDelay  time.Duration
	createErr   error
	commands    [][]string
	destroyed   int
	opts        []sandbox.CreateOptions
}

func (p *fakeProvider) Create(opts sandbox.CreateOptions) (sandbox.Sandbox, error) {
	p.mu.Lock()
	p.opts = append(p.opts, opts)
	p.mu.Unlock()
	if p.createErr != nil {
		return nil, p.createErr
	}
	_ = os.RemoveAll(opts.Workspace)
	if err := os.MkdirAll(opts.Workspace, 0o755); err != nil {
		return nil, err
	}
	if _, err := os.Stat(opts.EnvFile); err == nil {
		return nil, errors.New("env file existed before create")
	}
	return &fakeSandbox{Workspace: sandbox.Workspace{Root: opts.Workspace}, p: p}, nil
}

type fixture struct {
	pool   *pgxpool.Pool
	runner *Runner
	prov   *fakeProvider
	sink   *telemetry.MemorySink
	exp    db.Experiment
}

func setup(t *testing.T, prov *fakeProvider) *fixture {
	t.Helper()
	t.Setenv(tenancy.PepperEnv, "test")
	pool := dbtest.Fresh(t)
	ctx := context.Background()
	var tenantID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ('a', 'a') RETURNING id`).Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	spec, err := config.ParseExperiment(map[string]any{
		"name":     "hello",
		"runtimes": []any{map[string]any{"name": "rt", "image": "img:1", "command": []any{"agent"}}},
		"tasks":    map[string]any{"source": "inline", "items": []any{map[string]any{"id": "x", "prompt": "p"}}},
		"agents":   []any{map[string]any{"name": "fake", "runtime": "rt", "models": []any{"m"}}},
		"sandbox":  map[string]any{"network": "none"},
		"budget":   map[string]any{"per_trial_usd": 1},
		"graders":  []any{map[string]any{"type": "command", "name": "says_hello"}},
	}, "spec")
	if err != nil {
		t.Fatal(err)
	}
	tasks := []config.TaskSpec{{ID: "greet", Prompt: "say hello", Check: []string{"check", "hello"}}}
	var exp db.Experiment
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		exp, err = experiments.Submit(ctx, tx, tenancy.Principal{TenantID: tenantID, Role: "owner"}, spec, tasks)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.RunnerID = "r1"
	cfg.WorkspaceRoot = t.TempDir()
	sink := &telemetry.MemorySink{}
	r := New(cfg, pool, prov, sink)
	r.Artifacts = storage.NewLocalStore(filepath.Join(t.TempDir(), "artifacts"))
	return &fixture{pool, r, prov, sink, exp}
}

func (f *fixture) claimOne(t *testing.T) db.Trial {
	t.Helper()
	var got []db.Trial
	err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
		var err error
		got, err = Claim(context.Background(), tx, f.runner.Config.RunnerID, 1, time.Now(), LeaseDuration)
		return err
	})
	if err != nil || len(got) != 1 {
		t.Fatalf("claim: %v, %d trials", err, len(got))
	}
	return got[0]
}

func (f *fixture) trial(t *testing.T, id uuid.UUID) db.Trial {
	t.Helper()
	rows, _ := f.pool.Query(context.Background(), `SELECT * FROM trials WHERE id = $1`, id)
	trial, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Trial])
	if err != nil {
		t.Fatal(err)
	}
	return trial
}

func TestRunTrialEndToEnd(t *testing.T) {
	f := setup(t, &fakeProvider{})
	trial := f.claimOne(t)
	if err := f.runner.RunTrial(context.Background(), trial); err != nil {
		t.Fatal(err)
	}
	got := f.trial(t, trial.ID)
	if got.Status != "succeeded" || got.Score == nil || *got.Score != 1 || got.FinishedAt == nil {
		t.Fatalf("trial = %s, score %v", got.Status, got.Score)
	}
	ctx := context.Background()
	var passed bool
	var unrevoked, artifacts int
	_ = f.pool.QueryRow(ctx, `SELECT passed FROM grades WHERE trial_id = $1`, trial.ID).Scan(&passed)
	_ = f.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_keys WHERE trial_id = $1 AND revoked_at IS NULL`, trial.ID).Scan(&unrevoked)
	_ = f.pool.QueryRow(ctx, `SELECT count(*) FROM artifacts WHERE trial_id = $1 AND name IN ('answer.txt', 'transcript.jsonl')`, trial.ID).Scan(&artifacts)
	if !passed || unrevoked != 0 || artifacts != 2 {
		t.Fatalf("passed %v, unrevoked keys %d, artifacts %d", passed, unrevoked, artifacts)
	}
	if f.prov.destroyed == 0 {
		t.Fatal("the sandbox must be destroyed")
	}
	opts := f.prov.opts[0]
	if opts.Network != "" || opts.Labels[LabelTrial] != trial.ID.String() || opts.Labels[LabelRunner] != "r1" {
		t.Fatalf("create options = %+v", opts)
	}
	if _, err := os.Stat(opts.EnvFile); !os.IsNotExist(err) {
		t.Fatal("the env file (it holds the gateway key) must be removed")
	}
	var logged bool
	for _, e := range f.sink.Events() {
		if e.Kind == "log" {
			logged = true
		}
	}
	if !logged {
		t.Fatal("agent output must become log events")
	}
	var status string
	_ = f.pool.QueryRow(ctx, `SELECT status FROM experiments WHERE id = $1`, f.exp.ID).Scan(&status)
	if status != "running" && status != "finished" {
		t.Fatalf("experiment status %q", status)
	}
}

// The cleanup clock must start when the agent is done, not with the trial.
func TestAnAgentSlowerThanTheCleanupTimeoutKeepsItsResults(t *testing.T) {
	old := cleanupTimeout
	cleanupTimeout = time.Second
	t.Cleanup(func() { cleanupTimeout = old })
	f := setup(t, &fakeProvider{agentDelay: 1500 * time.Millisecond})
	trial := f.claimOne(t)
	if err := f.runner.RunTrial(context.Background(), trial); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := f.pool.QueryRow(context.Background(), `SELECT status FROM trials WHERE id = $1`, trial.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "succeeded" {
		t.Fatalf("status = %s, want succeeded", status)
	}
}

func TestAFailingAgentIsTheAgentsFault(t *testing.T) {
	f := setup(t, &fakeProvider{agentExit: 3})
	trial := f.claimOne(t)
	_ = f.runner.RunTrial(context.Background(), trial)
	got := f.trial(t, trial.ID)
	if got.Status != "failed" || got.FailureKind == nil || *got.FailureKind != "agent" || got.ExitCode == nil || *got.ExitCode != 3 {
		t.Fatalf("trial = %s / %v / %v", got.Status, got.FailureKind, got.ExitCode)
	}
}

func TestASandboxThatWontStartIsInfra(t *testing.T) {
	f := setup(t, &fakeProvider{createErr: errors.New("pull access denied")})
	trial := f.claimOne(t)
	_ = f.runner.RunTrial(context.Background(), trial)
	got := f.trial(t, trial.ID)
	if got.Status != "failed" || got.FailureKind == nil || *got.FailureKind != "infra" || !strings.Contains(*got.Error, "pull access denied") {
		t.Fatalf("trial = %s / %v / %v", got.Status, got.FailureKind, got.Error)
	}
	var unrevoked int
	_ = f.pool.QueryRow(context.Background(), `SELECT count(*) FROM gateway_keys WHERE revoked_at IS NULL`).Scan(&unrevoked)
	if unrevoked != 0 {
		t.Fatal("the gateway key must be revoked even when the sandbox never started")
	}
}

func TestCancelledTrialIsRecordedAsCancelled(t *testing.T) {
	f := setup(t, &fakeProvider{agentBlocks: true})
	trial := f.claimOne(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel(errCancelRequested)
	}()
	_ = f.runner.RunTrial(ctx, trial)
	if got := f.trial(t, trial.ID); got.Status != "cancelled" {
		t.Fatalf("status = %s", got.Status)
	}
	if f.prov.destroyed == 0 {
		t.Fatal("a cancelled trial's sandbox must still be destroyed")
	}
}

func TestShutdownReleasesTheTrial(t *testing.T) {
	f := setup(t, &fakeProvider{agentBlocks: true})
	trial := f.claimOne(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel(errShutdown)
	}()
	_ = f.runner.RunTrial(ctx, trial)
	got := f.trial(t, trial.ID)
	if got.Status != "queued" || got.LeaseOwner != nil || got.Attempts != 1 {
		t.Fatalf("trial = %s, owner %v, attempts %d", got.Status, got.LeaseOwner, got.Attempts)
	}
}

func TestGatewayOnlyWithoutANetworkFailsClosed(t *testing.T) {
	r := &Runner{Config: Config{}}
	tr := &trialRun{r: r}
	if _, err := tr.network(config.ExperimentSpec{Sandbox: config.SandboxPolicy{Network: "gateway-only"}}); err == nil {
		t.Fatal("gateway-only with no gateway network must not fall back to Docker's default network")
	}
}

func TestEnvFileRefusesNewlines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env")
	if err := writeEnvFile(path, map[string]string{"A": "1\nB=2"}); err == nil {
		t.Fatal("a newline in a value must be refused")
	}
	if err := writeEnvFile(path, map[string]string{"A": "1"}); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
}

func TestTheRunnersOCIRuntimeWins(t *testing.T) {
	f := setup(t, &fakeProvider{})
	f.runner.Config.OCIRuntime = "runsc"
	trial := f.claimOne(t)
	_ = f.runner.RunTrial(context.Background(), trial)
	if got := f.prov.opts[0].OCIRuntime; got != "runsc" {
		t.Fatalf("runtime %q, want the runner's runsc", got)
	}
}
