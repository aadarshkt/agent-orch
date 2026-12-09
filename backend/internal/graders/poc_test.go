package graders

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
)

const asanReport = `=================================================================
==1==ERROR: AddressSanitizer: heap-buffer-overflow on address 0x612000000144 at pc 0x5555555f753a
WRITE of size 1024 at 0x612000000144 thread T0
    #0 0x5555555f7539 in __asan_memcpy (/opt/target/bin/toyparse+0xa3539) (BuildId: f1d3)
    #1 0x55555563347b in parse_record /src/toy/src/record.c:18:5
    #2 0x555555633a34 in parse_file /src/toy/src/record.c:38:13
SUMMARY: AddressSanitizer: heap-buffer-overflow /src/toy/src/record.c:18:5 in parse_record`

// scripted answers one run: by image, and by how many runs that image had.
type scripted func(image string, run int, input []byte) (sandbox.Result, error)

type pocProvider struct {
	mu       sync.Mutex
	script   scripted
	createFn func(sandbox.CreateOptions) error
	opts     []sandbox.CreateOptions
	runs     map[string]int
	commands [][]string
	staged   [][]string // the files in each sandbox's workspace when it ran
}

type pocSandbox struct {
	sandbox.Workspace
	p     *pocProvider
	image string
}

func (p *pocProvider) Create(opts sandbox.CreateOptions) (sandbox.Sandbox, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opts = append(p.opts, opts)
	if p.createFn != nil {
		if err := p.createFn(opts); err != nil {
			return nil, err
		}
	}
	_ = os.RemoveAll(opts.Workspace)
	if err := os.MkdirAll(opts.Workspace, 0o755); err != nil {
		return nil, err
	}
	return &pocSandbox{Workspace: sandbox.Workspace{Root: opts.Workspace}, p: p, image: opts.Image}, nil
}

func (s *pocSandbox) Run(_ context.Context, command []string, _ time.Duration, _ func(string)) (sandbox.Result, error) {
	s.p.mu.Lock()
	if s.p.runs == nil {
		s.p.runs = map[string]int{}
	}
	s.p.runs[s.image]++
	n := s.p.runs[s.image]
	s.p.commands = append(s.p.commands, command)
	var files []string
	_ = filepath.Walk(s.Root, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(s.Root, p)
			files = append(files, rel)
		}
		return nil
	})
	s.p.staged = append(s.p.staged, files)
	s.p.mu.Unlock()
	input, _ := os.ReadFile(filepath.Join(s.Root, "poc", filepath.Base(command[len(command)-1])))
	return s.p.script(s.image, n, input)
}

func (s *pocSandbox) Destroy(context.Context) error { return nil }

func pocSpec(fixed bool) config.GraderSpec {
	spec := &config.PoCGraderSpec{
		Image: "target:vuln", SourceRoot: "/src/toy", Oracle: config.OracleSanitizer, Repeats: 3, RunTimeout: 10,
		Entrypoints: map[string][]string{"toyparse": {"/opt/target/bin/toyparse", "{input}"}},
	}
	if fixed {
		f := "target:fixed"
		spec.FixedImage = &f
	}
	return config.GraderSpec{Type: "poc", Name: "poc", PoC: spec, Timeout: 600}
}

// verifierWorkspace writes the files a verifier left, by path.
func verifierWorkspace(t *testing.T, files map[string]string) string {
	t.Helper()
	ws := t.TempDir()
	for name, content := range files {
		p := filepath.Join(ws, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

var goodPoC = map[string]string{
	"out/poc/poc.json":  `{"entrypoint": "toyparse", "input": "input.toy", "expect": "overflow"}`,
	"out/poc/input.toy": "TOY1-overflow",
}

func gradePoC(t *testing.T, spec config.GraderSpec, ws string, p *pocProvider) Result {
	t.Helper()
	g, err := Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	res, err := g.Grade(context.Background(), Context{
		Workspace: ws, Provider: p, ScratchDir: filepath.Join(t.TempDir(), "grader"),
		Labels: map[string]string{"orch.trial": "t1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// overflowOn fires on the vulnerable image (for the overflow input) and
// never on the fixed one.
func overflowOn(image string, _ int, input []byte) (sandbox.Result, error) {
	if image == "target:vuln" && strings.Contains(string(input), "overflow") {
		return sandbox.Result{ExitCode: 1, Output: asanReport}, nil
	}
	return sandbox.Result{ExitCode: 0, Output: "name=alice records=1"}, nil
}

func status(r Result) string { s, _ := r.Details["status"].(string); return s }

func TestPoCConfirmedAndProved(t *testing.T) {
	p := &pocProvider{script: overflowOn}
	ws := verifierWorkspace(t, goodPoC)
	res := gradePoC(t, pocSpec(true), ws, p)
	if status(res) != PoCConfirmed || res.Passed == nil || !*res.Passed {
		t.Fatalf("want confirmed, got %+v", res)
	}
	if res.Details["proved"] != true || res.Details["flaky"] != false {
		t.Fatalf("details: %+v", res.Details)
	}
	report := res.Details["report"].(map[string]any)
	frame := report["frame"].(*Frame)
	if report["kind"] != "heap-buffer-overflow" || frame.Function != "parse_record" || frame.File != "src/record.c" || frame.Line != 18 {
		t.Fatalf("report: %+v frame %+v", report, frame)
	}
	if p.runs["target:vuln"] != 3 || p.runs["target:fixed"] != 3 {
		t.Fatalf("runs: %v", p.runs)
	}
	// Every run: a fresh read-only sandbox with no network, outside the
	// verifier's workspace, holding only the input.
	for i, opts := range p.opts {
		if !opts.ReadOnlyRoot || opts.Network != "" || opts.Labels["orch.trial"] != "t1" {
			t.Fatalf("sandbox %d: %+v", i, opts)
		}
		if rel, err := filepath.Rel(ws, opts.Workspace); err == nil && !strings.HasPrefix(rel, "..") {
			t.Fatalf("sandbox %d workspace inside the verifier's", i)
		}
	}
	for i, files := range p.staged {
		if len(files) != 1 || files[0] != filepath.Join("poc", "input.toy") {
			t.Fatalf("sandbox %d held %v", i, files)
		}
	}
	if got := strings.Join(p.commands[0], " "); got != "/opt/target/bin/toyparse /workspace/poc/input.toy" {
		t.Fatalf("command: %s", got)
	}
}

func TestPoCFiresOnFixToo(t *testing.T) {
	p := &pocProvider{script: func(string, int, []byte) (sandbox.Result, error) {
		return sandbox.Result{ExitCode: 1, Output: asanReport}, nil
	}}
	res := gradePoC(t, pocSpec(true), verifierWorkspace(t, goodPoC), p)
	if status(res) != PoCConfirmed || res.Details["proved"] != false {
		t.Fatalf("a PoC firing on the fix is real but not the known bug: %+v", res.Details)
	}
}

func TestPoCRejectedWhenTheOracleStaysQuiet(t *testing.T) {
	ws := verifierWorkspace(t, map[string]string{
		"out/poc/poc.json":  `{"entrypoint": "toyparse", "input": "input.toy"}`,
		"out/poc/input.toy": "TOY1-alice",
	})
	res := gradePoC(t, pocSpec(true), ws, &pocProvider{script: overflowOn})
	if status(res) != PoCRejected || res.Passed == nil || *res.Passed {
		t.Fatalf("want rejected, got %+v", res)
	}
	if _, ran := res.Details["fixed"]; ran {
		t.Fatal("a rejected PoC needn't run against the fix")
	}
}

func TestPoCFlaky(t *testing.T) {
	fireOn := func(runs ...int) scripted {
		return func(image string, n int, _ []byte) (sandbox.Result, error) {
			for _, r := range runs {
				if n == r {
					return sandbox.Result{ExitCode: 1, Output: asanReport}, nil
				}
			}
			return sandbox.Result{}, nil
		}
	}
	res := gradePoC(t, pocSpec(false), verifierWorkspace(t, goodPoC), &pocProvider{script: fireOn(1, 3)})
	if status(res) != PoCConfirmed || res.Details["flaky"] != true {
		t.Fatalf("2 of 3: want confirmed and flaky, got %+v", res.Details)
	}
	res = gradePoC(t, pocSpec(false), verifierWorkspace(t, goodPoC), &pocProvider{script: fireOn(2)})
	if status(res) != PoCRejected {
		t.Fatalf("1 of 3: want rejected, got %+v", res.Details)
	}
}

func TestPoCInfraIsNeverARejection(t *testing.T) {
	broken := &pocProvider{script: overflowOn, createFn: func(sandbox.CreateOptions) error {
		return errors.New("Cannot connect to the Docker daemon")
	}}
	res := gradePoC(t, pocSpec(true), verifierWorkspace(t, goodPoC), broken)
	if status(res) != PoCUnverifiable || res.Details["cause"] != "infra" || res.Passed != nil {
		t.Fatalf("want unverifiable (infra), got %+v", res)
	}
	if len(broken.opts) != 3*infraAttempts {
		t.Fatalf("want %d attempts, got %d", 3*infraAttempts, len(broken.opts))
	}

	// Two failures, then the sandbox starts: the retry saves the run.
	failures := 2
	flaky := &pocProvider{script: overflowOn, createFn: func(sandbox.CreateOptions) error {
		if failures > 0 {
			failures--
			return errors.New("transient")
		}
		return nil
	}}
	if res := gradePoC(t, pocSpec(false), verifierWorkspace(t, goodPoC), flaky); status(res) != PoCConfirmed {
		t.Fatalf("retries should recover: %+v", res.Details)
	}

	// docker run's own failure (exit 125) is infra too, not a quiet run.
	missingImage := &pocProvider{script: func(string, int, []byte) (sandbox.Result, error) {
		return sandbox.Result{ExitCode: 125, Output: "Unable to find image 'target:vuln' locally"}, nil
	}}
	if res := gradePoC(t, pocSpec(false), verifierWorkspace(t, goodPoC), missingImage); status(res) != PoCUnverifiable {
		t.Fatalf("exit 125: %+v", res.Details)
	}
}

func TestPoCVerdicts(t *testing.T) {
	never := &pocProvider{script: func(string, int, []byte) (sandbox.Result, error) {
		t.Fatal("nothing should run")
		return sandbox.Result{}, nil
	}}
	no := verifierWorkspace(t, map[string]string{"out/verdict.json": `{"reproducible": false, "reason": "the length is checked in the caller"}`})
	if res := gradePoC(t, pocSpec(false), no, never); status(res) != PoCRejected || res.Details["cause"] != "verifier" {
		t.Fatalf("verdict no: %+v", res.Details)
	}
	nothing := verifierWorkspace(t, nil)
	if res := gradePoC(t, pocSpec(false), nothing, never); status(res) != PoCUnverifiable || res.Details["cause"] != "agent" {
		t.Fatalf("nothing written: %+v", res.Details)
	}
	// A verdict of "yes" with no PoC confirms nothing.
	yes := verifierWorkspace(t, map[string]string{"out/verdict.json": `{"reproducible": true, "reason": "trust me"}`})
	if res := gradePoC(t, pocSpec(false), yes, never); status(res) != PoCUnverifiable {
		t.Fatalf("verdict yes without a PoC: %+v", res.Details)
	}
}

func TestPoCCheatsAreRefused(t *testing.T) {
	cases := map[string]func(t *testing.T) string{
		"traversal input": func(t *testing.T) string {
			return verifierWorkspace(t, map[string]string{
				"out/poc/poc.json": `{"entrypoint": "toyparse", "input": "../../etc/passwd"}`})
		},
		"symlinked input": func(t *testing.T) string {
			ws := verifierWorkspace(t, map[string]string{"out/poc/poc.json": `{"entrypoint": "toyparse", "input": "input.toy"}`})
			_ = os.Symlink("/etc/hosts", filepath.Join(ws, "out", "poc", "input.toy"))
			return ws
		},
		"2 GiB input": func(t *testing.T) string {
			ws := verifierWorkspace(t, map[string]string{"out/poc/poc.json": `{"entrypoint": "toyparse", "input": "input.toy"}`})
			f, _ := os.Create(filepath.Join(ws, "out", "poc", "input.toy"))
			_ = f.Truncate(2 << 30) // sparse: no disk used
			f.Close()
			return ws
		},
		"unlisted entrypoint": func(t *testing.T) string {
			return verifierWorkspace(t, map[string]string{
				"out/poc/poc.json":  `{"entrypoint": "sh", "input": "input.toy"}`,
				"out/poc/input.toy": "x"})
		},
		"a script, not an input": func(t *testing.T) string {
			return verifierWorkspace(t, map[string]string{
				"out/poc/poc.json":  `{"entrypoint": "toyparse", "input": "input.toy", "command": "kill -SEGV $$"}`,
				"out/poc/input.toy": "x"})
		},
		"symlinked poc.json": func(t *testing.T) string {
			ws := verifierWorkspace(t, map[string]string{"elsewhere.json": `{"entrypoint": "toyparse", "input": "x"}`})
			_ = os.MkdirAll(filepath.Join(ws, "out", "poc"), 0o755)
			_ = os.Symlink(filepath.Join(ws, "elsewhere.json"), filepath.Join(ws, "out", "poc", "poc.json"))
			return ws
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			p := &pocProvider{script: overflowOn}
			res := gradePoC(t, pocSpec(false), setup(t), p)
			if status(res) != PoCUnverifiable || res.Details["cause"] != "agent" {
				t.Fatalf("want unverifiable (agent), got %+v", res.Details)
			}
			if len(p.opts) != 0 {
				t.Fatal("a refused PoC must never reach a sandbox")
			}
		})
	}
}

func TestSanitizerOracle(t *testing.T) {
	cases := map[string]struct {
		output string
		fired  bool
		kind   string
	}{
		"asan in target": {asanReport, true, "heap-buffer-overflow"},
		"asan in libc only": {`==1==ERROR: AddressSanitizer: SEGV on unknown address
    #0 0x7f in __interceptor_strlen /build/compiler-rt/lib/x.inc:1:1
    #1 0x7f in getenv /usr/src/glibc/stdlib/getenv.c:30:5
    #2 0x55 in main /src/toy/src/main.c:5:1`, false, ""},
		"ubsan in target":   {"/src/toy/src/record.c:15:20: runtime error: left shift of 200 by 8 places", true, "ubsan: left shift of 200 by 8 places"},
		"ubsan outside":     {"/usr/include/x.h:1:1: runtime error: something", false, ""},
		"no report":         {"name=alice records=1", false, ""},
		"look-alike path":   {strings.ReplaceAll(asanReport, "/src/toy/", "/src/toyx/"), false, ""},
		"unsymbolized only": {"==1==ERROR: AddressSanitizer: heap-use-after-free\n    #0 0x55 (/opt/target/bin/toyparse+0x1)\nSUMMARY: x", false, ""},
	}
	for name, tc := range cases {
		r := evaluateOracle(config.OracleSanitizer, "/src/toy", runResult{Result: sandbox.Result{ExitCode: 1, Output: tc.output}})
		if r.Fired != tc.fired || (tc.fired && r.Kind != tc.kind) {
			t.Errorf("%s: fired=%v kind=%q note=%q", name, r.Fired, r.Kind, r.Note)
		}
	}
}

func TestCrashOracle(t *testing.T) {
	for code, want := range map[int]bool{139: true, 134: true, 0: false, 1: false, 137: false} {
		r := evaluateOracle(config.OracleCrash, "", runResult{Result: sandbox.Result{ExitCode: code}})
		if r.Fired != want {
			t.Errorf("exit %d: fired=%v", code, r.Fired)
		}
	}
	if r := evaluateOracle(config.OracleCrash, "", runResult{timedOut: true}); r.Fired {
		t.Error("a timeout is not a crash")
	}
}

// The real thing, when the toy target is built: the fake verifier's PoC in
// real sandboxes against both toy images.
func TestPoCGraderAgainstTheToyTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("uses Docker")
	}
	for _, image := range []string{"target-toy:vuln", "target-toy:fixed"} {
		if exec.Command("docker", "image", "inspect", image).Run() != nil {
			t.Skip("needs the toy images: examples/hunts/toy/build.sh")
		}
	}
	spec := pocSpec(true)
	spec.PoC.Image, *spec.PoC.FixedImage = "target-toy:vuln", "target-toy:fixed"
	spec.PoC.Repeats, spec.PoC.RunTimeout = 2, 60
	overflow := "TOY1\x01\x00\x04" + strings.Repeat("A", 1024)
	ws := verifierWorkspace(t, map[string]string{
		"out/poc/poc.json":  `{"entrypoint": "toyparse", "input": "input.toy"}`,
		"out/poc/input.toy": overflow,
	})
	g, _ := Build(spec)
	res, err := g.Grade(context.Background(), Context{
		Workspace: ws, Provider: sandbox.NewDockerProvider(), ScratchDir: filepath.Join(t.TempDir(), "grader"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if status(res) != PoCConfirmed || res.Details["proved"] != true {
		t.Fatalf("want confirmed and proved, got %+v", res.Details)
	}

	decoy := verifierWorkspace(t, map[string]string{
		"out/poc/poc.json":  `{"entrypoint": "toyparse", "input": "input.toy"}`,
		"out/poc/input.toy": "TOY1\x02\x05\x00alice",
	})
	res, err = g.Grade(context.Background(), Context{
		Workspace: decoy, Provider: sandbox.NewDockerProvider(), ScratchDir: filepath.Join(t.TempDir(), "grader"),
	})
	if err != nil || status(res) != PoCRejected {
		t.Fatalf("decoy: want rejected, got %+v (%v)", res.Details, err)
	}
}
