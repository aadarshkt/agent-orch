package graders

// The PoC grader decides whether a verifier proved its issue. It is the one
// place a hunt's "confirmed" comes from, so it trusts nothing the verifier
// says about its own proof:
//
//   - The PoC is data, not code: an input file for an entrypoint the hunt's
//     target defines. A script could print whatever the oracle looks for;
//     an input fed to the target's own binary can't.
//   - It runs in fresh sandboxes from the target image, never the
//     verifier's: no network, a read-only root, and a workspace holding only
//     the input file. Whatever the verifier edited or rebuilt is gone.
//   - The oracle (a sanitizer report in the target's code, or a crash
//     signal) is the target's choice, and it is read from the run's output
//     by this grader.
//   - It runs Repeats times. Every run firing is confirmed; most of them
//     firing is confirmed and flaky; fewer is rejected.
//   - For a benchmark, the same PoC runs against the fixed image too:
//     proved means it fires on the vulnerable build and never on the fix.
//
// The verifier's own verdict.json ("not reproducible") is recorded, and
// rejects the issue when there is no PoC; it never confirms anything.
//
// Outcomes, as details["status"] with Passed:
//
//	confirmed     true
//	rejected      false   (the oracle didn't fire, or the verifier said no)
//	unverifiable  nil     (cause "agent": no usable PoC; cause "infra": the
//	                       sandboxes kept failing, which is never a rejection)

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
)

const (
	// PoCDir is where a verifier writes its proof, relative to the workspace.
	PoCDir = "out/poc"
	// VerdictFile is where a verifier says a claim doesn't hold.
	VerdictFile = "out/verdict.json"
	// MaxPoCInputBytes bounds a PoC input.
	MaxPoCInputBytes = 1 << 20
	// infraAttempts is how many times a run is tried when the sandbox
	// itself fails, before the grade gives up as an infra problem.
	infraAttempts = 3
	// pocOutputTail is how much of a firing run's output a grade keeps.
	pocOutputTail = 4096
)

// PoC statuses.
const (
	PoCConfirmed    = "confirmed"
	PoCRejected     = "rejected"
	PoCUnverifiable = "unverifiable"
)

type PoCGrader struct {
	Spec config.GraderSpec
}

func (g *PoCGrader) Name() string { return g.Spec.Name }

// pocFile is out/poc/poc.json.
type pocFile struct {
	Entrypoint string `json:"entrypoint"`
	Input      string `json:"input"`
	Expect     string `json:"expect"`
}

type verdictFile struct {
	Reproducible *bool  `json:"reproducible"`
	Reason       string `json:"reason"`
}

var inputNameRE = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,99}$`)

func (g *PoCGrader) Grade(ctx context.Context, gc Context) (Result, error) {
	spec := g.Spec.PoC
	details := map[string]any{"oracle": spec.Oracle}
	result := func(status, cause, reason string) (Result, error) {
		details["status"] = status
		if cause != "" {
			details["cause"] = cause
		}
		if reason != "" {
			details["reason"] = reason
		}
		var passed *bool
		switch status {
		case PoCConfirmed:
			passed = ptr(true)
		case PoCRejected:
			passed = ptr(false)
		}
		return Result{Grader: g.Name(), Passed: passed, Details: details}, nil
	}

	verdict, verdictErr := readVerdict(gc.Workspace)
	if verdict != nil {
		details["verifier_verdict"] = verdict
	}

	poc, input, err := readPoC(gc.Workspace, spec)
	if err != nil {
		var missing *missingPoC
		if errors.As(err, &missing) && verdict != nil && verdict.Reproducible != nil && !*verdict.Reproducible {
			return result(PoCRejected, "verifier", "the verifier concluded the claim does not hold: "+verdict.Reason)
		}
		if verdictErr != nil {
			details["verdict_error"] = verdictErr.Error()
		}
		return result(PoCUnverifiable, "agent", err.Error())
	}
	sum := sha256.Sum256(input)
	details["entrypoint"] = poc.Entrypoint
	details["input"] = map[string]any{"name": poc.Input, "bytes": len(input), "sha256": hex.EncodeToString(sum[:])}
	if poc.Expect != "" {
		details["expect"] = poc.Expect
	}
	if gc.Provider == nil || gc.ScratchDir == "" {
		return Result{}, errors.New("the poc grader needs a sandbox provider and a scratch directory")
	}

	vuln := g.runAll(ctx, gc, spec.Image, poc, input, "vuln")
	details["vuln"] = vuln.summary()
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if vuln.infra > 0 && vuln.fired+vuln.quiet == 0 {
		return result(PoCUnverifiable, "infra", "every run on the target image failed to start: "+vuln.lastInfra)
	}
	if vuln.firing != nil {
		details["report"] = vuln.firing
	}
	ran := vuln.fired + vuln.quiet
	// At least two thirds of the runs that ran must fire.
	if vuln.fired == 0 || vuln.fired*3 < ran*2 {
		return result(PoCRejected, "oracle", fmt.Sprintf("the oracle fired in %d of %d runs", vuln.fired, ran))
	}
	details["flaky"] = vuln.fired < ran

	if spec.FixedImage != nil {
		fixed := g.runAll(ctx, gc, *spec.FixedImage, poc, input, "fixed")
		details["fixed"] = fixed.summary()
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		switch {
		case fixed.fired > 0:
			details["proved"] = false
			details["proved_reason"] = fmt.Sprintf("it also fires on the fixed build (%d of %d runs)", fixed.fired, fixed.fired+fixed.quiet)
		case fixed.quiet == 0:
			// Unknown, not false: the fixed build never ran.
			details["proved_reason"] = "the fixed image never ran: " + fixed.lastInfra
		default:
			details["proved"] = true
		}
	}
	return result(PoCConfirmed, "", "")
}

// missingPoC is a verifier that wrote no poc.json at all (as opposed to a
// broken one).
type missingPoC struct{ msg string }

func (e *missingPoC) Error() string { return e.msg }

func readPoC(workspace string, spec *config.PoCGraderSpec) (pocFile, []byte, error) {
	var poc pocFile
	raw, err := readWorkspaceFile(workspace, PoCDir+"/poc.json", 64<<10)
	if err != nil {
		if strings.Contains(err.Error(), "didn't write it") {
			return poc, nil, &missingPoC{"no PoC: " + err.Error()}
		}
		return poc, nil, err
	}
	if err := decodeStrictJSON(raw, &poc); err != nil {
		return poc, nil, fmt.Errorf("poc.json: %v", err)
	}
	if _, ok := spec.Entrypoints[poc.Entrypoint]; !ok {
		return poc, nil, fmt.Errorf("poc.json: entrypoint %q is not one of the target's", clipString(poc.Entrypoint, 64))
	}
	if !inputNameRE.MatchString(poc.Input) {
		return poc, nil, fmt.Errorf("poc.json: input %q must be a plain file name in out/poc", clipString(poc.Input, 64))
	}
	input, err := readWorkspaceFile(workspace, PoCDir+"/"+poc.Input, MaxPoCInputBytes)
	if err != nil {
		return poc, nil, fmt.Errorf("PoC input: %v", err)
	}
	poc.Expect = clipString(poc.Expect, 500)
	return poc, input, nil
}

func readVerdict(workspace string) (*verdictFile, error) {
	raw, err := readWorkspaceFile(workspace, VerdictFile, 64<<10)
	if err != nil {
		if strings.Contains(err.Error(), "didn't write it") {
			return nil, nil
		}
		return nil, err
	}
	var v verdictFile
	if err := decodeStrictJSON(raw, &v); err != nil {
		return nil, fmt.Errorf("verdict.json: %v", err)
	}
	v.Reason = clipString(v.Reason, 2000)
	return &v, nil
}

// runs is what Repeats runs on one image came to.
type runs struct {
	fired, quiet, infra int
	lastInfra           string
	firing              map[string]any // the first firing run's report
	each                []map[string]any
}

func (r *runs) summary() map[string]any {
	return map[string]any{"fired": r.fired, "quiet": r.quiet, "infra_failed": r.infra, "runs": r.each}
}

func (g *PoCGrader) runAll(ctx context.Context, gc Context, image string, poc pocFile, input []byte, label string) *runs {
	spec := g.Spec.PoC
	out := &runs{}
	for i := 0; i < spec.Repeats && ctx.Err() == nil; i++ {
		res, err := g.runOnce(ctx, gc, image, poc, input, fmt.Sprintf("%s-%d", label, i+1))
		if err != nil {
			out.infra++
			out.lastInfra = err.Error()
			out.each = append(out.each, map[string]any{"infra_error": err.Error()})
			continue
		}
		report := evaluateOracle(spec.Oracle, spec.SourceRoot, res)
		run := map[string]any{"exit_code": res.ExitCode, "fired": report.Fired, "duration_ms": res.duration.Milliseconds()}
		if res.timedOut {
			run["timed_out"] = true
		}
		if report.Note != "" {
			run["note"] = report.Note
		}
		out.each = append(out.each, run)
		if report.Fired {
			out.fired++
			if out.firing == nil {
				out.firing = report.details(res.Output)
			}
		} else {
			out.quiet++
		}
	}
	return out
}

type runResult struct {
	sandbox.Result
	timedOut bool
	duration time.Duration
}

// runOnce runs the PoC once in a fresh sandbox, retrying when the sandbox
// itself fails (not when the PoC does). A timeout is a run, not a failure:
// the oracle decides what it means.
func (g *PoCGrader) runOnce(ctx context.Context, gc Context, image string, poc pocFile, input []byte, name string) (runResult, error) {
	spec := g.Spec.PoC
	command := make([]string, len(spec.Entrypoints[poc.Entrypoint]))
	for i, arg := range spec.Entrypoints[poc.Entrypoint] {
		command[i] = strings.ReplaceAll(arg, config.InputPlaceholder, sandbox.ContainerWorkspace+"/poc/"+poc.Input)
	}
	timeout := time.Duration(float64(spec.RunTimeout) * float64(time.Second))

	var lastErr error
	for attempt := 1; attempt <= infraAttempts; attempt++ {
		if ctx.Err() != nil {
			return runResult{}, ctx.Err()
		}
		res, err := func() (runResult, error) {
			opts := sandbox.CreateOptions{
				Workspace:    filepath.Join(gc.ScratchDir, name),
				Image:        image,
				NameHint:     "poc-" + name,
				Network:      "", // none
				Labels:       gc.Labels,
				ReadOnlyRoot: true,
				Limits:       sandbox.ResourceLimits{CPUs: "1", Memory: "2g"},
			}
			if spec.Platform != nil {
				opts.Platform = *spec.Platform
			}
			if err := os.MkdirAll(gc.ScratchDir, 0o700); err != nil {
				return runResult{}, err
			}
			sb, err := gc.Provider.Create(opts)
			if err != nil {
				return runResult{}, err
			}
			defer func() {
				_ = sb.Destroy(context.WithoutCancel(ctx))
				_ = os.RemoveAll(opts.Workspace)
			}()
			if _, err := sb.StageBytes("poc/"+poc.Input, input); err != nil {
				return runResult{}, err
			}
			// The image may run as any user; the input must be readable.
			_ = os.Chmod(filepath.Join(sb.Dir(), "poc"), 0o755)
			_ = os.Chmod(filepath.Join(sb.Dir(), "poc", poc.Input), 0o644)
			start := time.Now()
			out, err := sb.Run(ctx, command, timeout, nil)
			if errors.Is(err, sandbox.ErrTimeout) {
				return runResult{timedOut: true, duration: time.Since(start)}, nil
			}
			if err != nil {
				return runResult{}, err
			}
			if dockerStartFailed(out) {
				return runResult{}, fmt.Errorf("the container did not start (exit %d): %s", out.ExitCode, tail(out.Output, 300))
			}
			return runResult{Result: out, duration: time.Since(start)}, nil
		}()
		if err == nil {
			return res, nil
		}
		lastErr = err
	}
	return runResult{}, fmt.Errorf("%d attempts: %w", infraAttempts, lastErr)
}

// dockerStartFailed recognizes `docker run` failing before the command ran:
// exit 125 (daemon error, e.g. no such image), 126 or 127 (the command
// can't run) with Docker's own message.
func dockerStartFailed(out sandbox.Result) bool {
	switch out.ExitCode {
	case 125:
		return true
	case 126, 127:
		return strings.Contains(out.Output, "OCI runtime") || strings.Contains(out.Output, "docker:")
	}
	return false
}

// ── oracles ──────────────────────────────────────────────────────────────

// OracleReport is what an oracle saw in one run.
type OracleReport struct {
	Fired bool
	Kind  string // e.g. heap-buffer-overflow, SIGSEGV
	Frame *Frame // the first frame in the target's own code
	Note  string // why it didn't fire, when something almost did
}

// Frame is one symbolized stack frame.
type Frame struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

func (r OracleReport) details(output string) map[string]any {
	d := map[string]any{"kind": r.Kind, "output_tail": tail(output, pocOutputTail)}
	if r.Frame != nil {
		d["frame"] = r.Frame
	}
	return d
}

var (
	asanHeaderRE = regexp.MustCompile(`ERROR: (AddressSanitizer|LeakSanitizer|MemorySanitizer|ThreadSanitizer): ([A-Za-z0-9_-]+)`)
	// "    #1 0x55555563347b in parse_record /src/toy/src/record.c:18:5"
	frameRE = regexp.MustCompile(`^\s*#\d+ 0x[0-9a-fA-F]+ in (\S+) (/[^\s:]+):(\d+)`)
	// "/src/toy/src/record.c:18:5: runtime error: ..."
	ubsanRE = regexp.MustCompile(`^(/[^\s:]+):(\d+):\d+: runtime error: (.*)$`)
)

// Signals that count as a crash, by the exit code Docker reports (128 + n).
var crashSignals = map[int]string{132: "SIGILL", 133: "SIGTRAP", 134: "SIGABRT", 135: "SIGBUS", 136: "SIGFPE", 139: "SIGSEGV"}

// evaluateOracle reads one run's output and exit code.
func evaluateOracle(oracle, sourceRoot string, res runResult) OracleReport {
	if res.timedOut {
		return OracleReport{Note: "timed out"}
	}
	switch oracle {
	case config.OracleCrash:
		if sig, ok := crashSignals[res.ExitCode]; ok {
			return OracleReport{Fired: true, Kind: sig}
		}
		return OracleReport{}
	case config.OracleSanitizer:
		return sanitizerReport(res.Output, sourceRoot)
	}
	return OracleReport{Note: "unknown oracle " + strconv.Quote(oracle)}
}

// sanitizerReport finds a sanitizer error whose first frame outside the
// sanitizer runtime is in the target's source. A report from somewhere else
// (the C library, a fuzzer driver) is noted but doesn't fire.
func sanitizerReport(output, sourceRoot string) OracleReport {
	root := strings.TrimRight(sourceRoot, "/") + "/"
	lines := strings.Split(output, "\n")
	for i, line := range lines {
		if m := ubsanRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			n, _ := strconv.Atoi(m[2])
			if strings.HasPrefix(m[1], root) {
				return OracleReport{Fired: true, Kind: "ubsan: " + clipString(m[3], 120),
					Frame: &Frame{File: strings.TrimPrefix(m[1], root), Line: n}}
			}
			continue
		}
		header := asanHeaderRE.FindStringSubmatch(line)
		if header == nil {
			continue
		}
		kind := header[2]
		for _, frameLine := range lines[i+1:] {
			m := frameRE.FindStringSubmatch(frameLine)
			if m == nil {
				if strings.HasPrefix(strings.TrimSpace(frameLine), "SUMMARY:") {
					break
				}
				continue
			}
			if runtimeFrame(m[1], m[2]) {
				continue
			}
			if strings.HasPrefix(m[2], root) {
				n, _ := strconv.Atoi(m[3])
				return OracleReport{Fired: true, Kind: kind,
					Frame: &Frame{Function: m[1], File: strings.TrimPrefix(m[2], root), Line: n}}
			}
			return OracleReport{Note: fmt.Sprintf("%s report, but its first frame (%s in %s) is outside %s", kind, m[1], m[2], sourceRoot)}
		}
		return OracleReport{Note: kind + " report without a symbolized frame in the target's source"}
	}
	return OracleReport{}
}

// runtimeFrame is a frame inside the sanitizer runtime or its interceptors.
func runtimeFrame(function, file string) bool {
	for _, prefix := range []string{"__asan", "__interceptor", "__sanitizer", "__ubsan", "__msan", "__lsan", "__tsan"} {
		if strings.HasPrefix(function, prefix) {
			return true
		}
	}
	return strings.Contains(file, "compiler-rt") || strings.Contains(file, "libsanitizer")
}

func decodeStrictJSON(data []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

func clipString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}
