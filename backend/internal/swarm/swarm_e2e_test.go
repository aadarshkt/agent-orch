package swarm_test

// A swarm end to end against Postgres: the real runner (with a scripted
// sandbox instead of Docker), real git checkouts of a two-commit repo, the
// controller, and the API's report.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/api"
	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
	"github.com/aadarshkt/agent-orch/backend/internal/runner"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
	"github.com/aadarshkt/agent-orch/backend/internal/storage"
	"github.com/aadarshkt/agent-orch/backend/internal/swarm"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// scriptedSandbox plays every part with Go instead of containers:
//
//   - discovery agents report a real path traversal in store.py (from two
//     scopes, with different CWEs of one family, so dedup must merge them)
//     and a false positive in config.py;
//   - verification agents write a PoC that "works" for the traversal and
//     not for the false positive;
//   - running a PoC "works" when its script says exit 0 AND the checked-out
//     store.py has no realpath check, so the fixed commit really has to be
//     what was checked out.
type scriptedSandbox struct{ sandbox.Workspace }

func (s *scriptedSandbox) Purge(context.Context) error   { return os.RemoveAll(s.Root) }
func (s *scriptedSandbox) Destroy(context.Context) error { return nil }

func (s *scriptedSandbox) file(rel string) string {
	raw, _ := os.ReadFile(filepath.Join(s.Root, rel))
	return string(raw)
}

func (s *scriptedSandbox) write(rel, content string) error {
	p := filepath.Join(s.Root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(content), 0o644)
}

func (s *scriptedSandbox) Run(_ context.Context, command []string, _ time.Duration, _ func(string)) (sandbox.Result, error) {
	joined := strings.Join(command, " ")
	switch {
	case joined == "true":
		return sandbox.Result{}, nil
	case command[0] == "bash": // a PoC run: verify's grader or replay's check
		script := s.file("out/poc/run.sh")
		if strings.Contains(joined, "/workspace/task/files/poc/") {
			script = s.file("task/files/poc/run.sh")
		}
		if strings.Contains(script, "exit 0") && !strings.Contains(s.file("repo/store.py"), "realpath") {
			return sandbox.Result{ExitCode: 0, Output: "read ../secret"}, nil
		}
		return sandbox.Result{ExitCode: 1, Output: "not reproduced"}, nil
	}

	var task config.TaskSpec
	if err := json.Unmarshal([]byte(s.file("task/task.json")), &task); err != nil {
		return sandbox.Result{}, err
	}
	switch task.Metadata["swarm_phase"] {
	case swarm.PhaseDiscover:
		switch task.ID {
		case "authz": // an agent that crashes
			return sandbox.Result{ExitCode: 1}, nil
		case "redos": // an agent stopped by the time limit after saving a finding
			if err := s.write("out/findings.json", `{"version": 1, "findings": [{"title": "Path traversal in read_file",
				"cwe": "CWE-22", "file": "store.py", "line_start": 3}]}`); err != nil {
				return sandbox.Result{}, err
			}
			return sandbox.Result{}, sandbox.ErrTimeout
		}
		findings := `{"version": 1, "findings": [
			{"title": "eval of config value", "cwe": "CWE-95", "file": "config.py", "line_start": 2, "description": "maybe"}]}`
		if task.ID == "path-traversal" {
			findings = `{"version": 1, "findings": [{"title": "Path traversal in read_file", "cwe": "CWE-22",
				"severity": "high", "file": "store.py", "line_start": 3, "line_end": 4,
				"description": "name is joined to base without a check", "evidence": "read_file(base, name)"}]}`
		} else if task.ID == "injection" {
			findings = `{"version": 1, "findings": [{"title": "Relative path traversal", "cwe": "CWE-23",
				"file": "/workspace/repo/store.py", "line": 4},
				{"title": "eval of config value", "cwe": "CWE-95", "file": "config.py", "line_start": 2}]}`
		}
		return sandbox.Result{}, s.write("out/findings.json", findings)
	case swarm.PhaseVerify:
		code := "1"
		if strings.Contains(task.Prompt, "traversal") {
			code = "0"
		}
		if err := s.write("out/poc/run.sh", "python3 poc.py\nexit "+code+"\n"); err != nil {
			return sandbox.Result{}, err
		}
		return sandbox.Result{}, s.write("out/poc/poc.py", "print('poc')\n")
	}
	return sandbox.Result{ExitCode: 2}, nil
}

type scriptedProvider struct{}

func (scriptedProvider) Create(opts sandbox.CreateOptions) (sandbox.Sandbox, error) {
	_ = os.RemoveAll(opts.Workspace)
	if err := os.MkdirAll(opts.Workspace, 0o755); err != nil {
		return nil, err
	}
	return &scriptedSandbox{sandbox.Workspace{Root: opts.Workspace}}, nil
}

// toyRepo makes a repo whose "vulnerable" branch reads any path and whose
// "fixed" branch checks it with realpath.
func toyRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q", "-b", "vulnerable")
	write("store.py", "import os\ndef read_file(base, name):\n    path = os.path.join(base, name)\n    return open(path).read()\n")
	write("config.py", "def load(v):\n    return int(v)\n")
	run("add", ".")
	run("commit", "-q", "-m", "vulnerable")
	run("checkout", "-q", "-b", "fixed")
	write("store.py", "import os\ndef read_file(base, name):\n    path = os.path.realpath(os.path.join(base, name))\n"+
		"    if not path.startswith(os.path.realpath(base) + os.sep):\n        raise ValueError(name)\n    return open(path).read()\n")
	run("commit", "-q", "-am", "fix")
	return dir
}

type world struct {
	pool     *pgxpool.Pool
	handler  http.Handler
	runner   *runner.Runner
	ctrl     *swarm.Controller
	tenantID uuid.UUID
	key      string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	t.Setenv(tenancy.PepperEnv, "test")
	pool := dbtest.Fresh(t)
	w := &world{pool: pool, handler: api.New(dbtest.OpenAgain(t, pool, tenancy.ConfigureRLS)), ctrl: &swarm.Controller{DB: pool}}
	w.tenantID, w.key = addTenant(t, pool, "acme")

	cfg := runner.DefaultConfig()
	cfg.RunnerID = "r1"
	cfg.WorkspaceRoot = t.TempDir()
	cfg.GitCacheRoot = t.TempDir()
	w.runner = runner.New(cfg, pool, scriptedProvider{}, &telemetry.MemorySink{})
	w.runner.Artifacts = storage.NewLocalStore(t.TempDir())
	return w
}

func addTenant(t *testing.T, pool *pgxpool.Pool, slug string) (uuid.UUID, string) {
	t.Helper()
	ctx := context.Background()
	var id uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ($1, $1) RETURNING id`, slug).Scan(&id); err != nil {
		t.Fatal(err)
	}
	k := tenancy.GenerateKey("ak")
	if _, err := pool.Exec(ctx, `INSERT INTO api_keys (tenant_id, name, prefix, key_hash, role) VALUES ($1, 'k', $2, $3, 'member')`,
		id, k.Prefix, k.KeyHash); err != nil {
		t.Fatal(err)
	}
	return id, k.Plaintext
}

func (w *world) do(t *testing.T, method, path, key string, body any, out any) int {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+key)
	resp := httptest.NewRecorder()
	w.handler.ServeHTTP(resp, req)
	if out != nil && resp.Code < 300 {
		if err := json.Unmarshal(resp.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v (%s)", method, path, err, resp.Body)
		}
	}
	if resp.Code >= 300 && out != nil {
		t.Logf("%s %s: %d %s", method, path, resp.Code, resp.Body)
	}
	return resp.Code
}

// drain runs every queued trial, then lets the controller step, until the
// swarm stops being active.
func (w *world) drain(t *testing.T, id uuid.UUID) swarm.Detail {
	t.Helper()
	ctx := context.Background()
	for range 10 {
		for {
			var got []db.Trial
			err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
				var err error
				got, err = runner.Claim(ctx, tx, "r1", 50, time.Now(), runner.LeaseDuration)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) == 0 {
				break
			}
			for _, tr := range got {
				if err := w.runner.RunTrial(ctx, tr); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := w.ctrl.Step(ctx); err != nil {
			t.Fatal(err)
		}
		d, err := swarm.Get(ctx, w.pool, w.tenantID, id)
		if err != nil {
			t.Fatal(err)
		}
		if !swarm.Active(d.Phase) {
			return d
		}
	}
	t.Fatal("the swarm never finished")
	return swarm.Detail{}
}

func swarmYAML(repo string) string {
	return `
kind: swarm
name: toy
target: {repo: "` + repo + `", commit: vulnerable, fixed_commit: fixed}
runtime: {name: fake, image: fake:1, command: [agent]}
model: m
scopes: [path-traversal, injection]
replicas: 2
sandbox: {network: none}
budget: {per_trial_usd: 1}
`
}

func TestASwarmFindsVerifiesAndConfirmsTheKnownBug(t *testing.T) {
	w := newWorld(t)
	repo := toyRepo(t)

	var created swarm.Detail
	if code := w.do(t, "POST", "/swarms", w.key, map[string]any{"yaml": swarmYAML(repo)}, &created); code != http.StatusCreated {
		t.Fatalf("POST /swarms: %d", code)
	}
	if created.Phase != swarm.PhaseDiscover || len(created.Experiments) != 1 || created.Experiments[0].Trials != 4 {
		t.Fatalf("created = %+v", created)
	}

	d := w.drain(t, created.ID)
	if d.Phase != swarm.PhaseDone {
		t.Fatalf("phase %s, error %v", d.Phase, d.Error)
	}
	// 2 replicas: path-traversal reports 1 each, injection 2 each.
	st := d.Stats
	if st.Findings != 6 || st.Groups != 2 || st.WithPoC != 2 || st.Confirmed != 1 {
		t.Fatalf("stats = %+v", st)
	}
	if st.FalsePositives == nil || *st.FalsePositives != 1 || st.KnownVulnFound == nil || !*st.KnownVulnFound {
		t.Fatalf("stats = %+v", st)
	}
	if len(d.Experiments) != 3 {
		t.Fatalf("experiments = %+v", d.Experiments)
	}
	byVerdict := map[string]swarm.GroupOut{}
	for _, g := range d.Groups {
		byVerdict[g.Verdict] = g
	}
	conf, ok := byVerdict[swarm.VerdictConfirmed]
	if !ok || conf.File != "store.py" || conf.Reports != 4 || len(conf.Scopes) != 2 || conf.FixedReplayPassed == nil || *conf.FixedReplayPassed {
		t.Fatalf("confirmed group = %+v (groups %+v)", conf, d.Groups)
	}
	if fp, ok := byVerdict[swarm.VerdictNotReproduced]; !ok || fp.File != "config.py" {
		t.Fatalf("groups = %+v", d.Groups)
	}

	var gd swarm.GroupDetail
	if code := w.do(t, "GET", "/swarms/"+d.ID.String()+"/groups/"+conf.ID.String(), w.key, nil, &gd); code != 200 {
		t.Fatalf("GET group: %d", code)
	}
	if !strings.Contains(gd.PoC["run.sh"], "exit 0") || gd.PoC["poc.py"] == "" || len(gd.Findings) != 4 {
		t.Fatalf("group detail = %+v", gd)
	}
	var findings []swarm.FindingOut
	if code := w.do(t, "GET", "/swarms/"+d.ID.String()+"/findings", w.key, nil, &findings); code != 200 || len(findings) != 6 {
		t.Fatalf("findings: %d, %d", code, len(findings))
	}
}

func TestTenantsNeverSeeEachOthersSwarms(t *testing.T) {
	w := newWorld(t)
	repo := toyRepo(t)
	_, otherKey := addTenant(t, w.pool, "other")

	var created swarm.Detail
	if code := w.do(t, "POST", "/swarms", w.key, map[string]any{"yaml": swarmYAML(repo)}, &created); code != http.StatusCreated {
		t.Fatalf("POST /swarms: %d", code)
	}
	var listed []swarm.Summary
	w.do(t, "GET", "/swarms", otherKey, nil, &listed)
	if len(listed) != 0 {
		t.Fatalf("the other tenant sees %d swarms", len(listed))
	}
	for _, path := range []string{"/swarms/" + created.ID.String(), "/swarms/" + created.ID.String() + "/findings"} {
		if code := w.do(t, "GET", path, otherKey, nil, nil); code != http.StatusNotFound {
			t.Fatalf("GET %s as another tenant: %d", path, code)
		}
	}
	if code := w.do(t, "POST", "/swarms/"+created.ID.String()+"/cancel", otherKey, nil, nil); code != http.StatusNotFound {
		t.Fatalf("cancel as another tenant: %d", code)
	}
}

func TestCancellingASwarmStopsItsPhase(t *testing.T) {
	w := newWorld(t)
	repo := toyRepo(t)
	var created swarm.Detail
	w.do(t, "POST", "/swarms", w.key, map[string]any{"yaml": swarmYAML(repo)}, &created)

	var d swarm.Detail
	if code := w.do(t, "POST", "/swarms/"+created.ID.String()+"/cancel", w.key, nil, &d); code != http.StatusAccepted {
		t.Fatalf("cancel: %d", code)
	}
	if d.Phase != swarm.PhaseCancelled || d.Experiments[0].Status != "cancelled" || d.Experiments[0].Cancelled != 4 {
		t.Fatalf("after cancel = %+v", d)
	}
	if err := w.ctrl.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestASwarmWithNoFindingsIsDone(t *testing.T) {
	w := newWorld(t)
	repo := toyRepo(t)
	yaml := strings.Replace(swarmYAML(repo), "scopes: [path-traversal, injection]", "scopes: [ssrf]", 1)
	var created swarm.Detail
	if code := w.do(t, "POST", "/swarms", w.key, map[string]any{"yaml": yaml}, &created); code != http.StatusCreated {
		t.Fatalf("POST: %d", code)
	}
	// The ssrf agents report the config.py false positive only.
	d := w.drain(t, created.ID)
	if d.Phase != swarm.PhaseDone || d.Stats.Confirmed != 0 || d.Stats.KnownVulnFound == nil || *d.Stats.KnownVulnFound {
		t.Fatalf("detail = %+v", d)
	}
}

// runScopes runs the toy swarm with other scopes.
func runScopes(t *testing.T, scopes string) swarm.Detail {
	t.Helper()
	w := newWorld(t)
	yaml := strings.Replace(swarmYAML(toyRepo(t)), "scopes: [path-traversal, injection]", "scopes: ["+scopes+"]", 1)
	var created swarm.Detail
	if code := w.do(t, "POST", "/swarms", w.key, map[string]any{"yaml": yaml}, &created); code != http.StatusCreated {
		t.Fatalf("POST: %d", code)
	}
	return w.drain(t, created.ID)
}

func TestASwarmWhoseAgentsAllCrashFails(t *testing.T) {
	d := runScopes(t, "authz")
	if d.Phase != swarm.PhaseFailed || d.Error == nil || !strings.Contains(*d.Error, "none of the 2 discover trials succeeded") {
		t.Fatalf("phase %s, error %v", d.Phase, d.Error)
	}
	if d.Stats.KnownVulnFound != nil {
		t.Fatal("a failed swarm can't say the known vulnerability wasn't found")
	}
}

func TestSomeCrashedAgentsAreAWarning(t *testing.T) {
	d := runScopes(t, "authz, path-traversal")
	if d.Phase != swarm.PhaseDone || d.Stats.Confirmed != 1 {
		t.Fatalf("phase %s, stats %+v", d.Phase, d.Stats)
	}
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "2 of 4 discover trials failed") {
		t.Fatalf("warnings = %q", d.Warnings)
	}
}

func TestFindingsSavedBeforeATimeoutCount(t *testing.T) {
	d := runScopes(t, "redos")
	if d.Phase != swarm.PhaseDone || d.Stats.Findings != 2 || d.Stats.Confirmed != 1 || len(d.Warnings) != 1 {
		t.Fatalf("phase %s, stats %+v, warnings %q", d.Phase, d.Stats, d.Warnings)
	}
}

func TestInvalidSwarmsAre422(t *testing.T) {
	w := newWorld(t)
	for _, body := range []map[string]any{
		{},
		{"yaml": "kind: swarm\nname: x\n"},
		{"yaml": ": not yaml"},
		{"spec": map[string]any{"kind": "swarm"}, "yaml": "kind: swarm"},
	} {
		if code := w.do(t, "POST", "/swarms", w.key, body, nil); code != http.StatusUnprocessableEntity {
			t.Errorf("%v: %d, want 422", body, code)
		}
	}
}
