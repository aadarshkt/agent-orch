package spec

// Milestone 3: one trial end to end, safely: contract env, failure
// classification, sandbox policy. BUILD_GUIDE step 3.

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aadarshkt/agent-orch/backend/internal/runner"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
	"github.com/aadarshkt/agent-orch/backend/internal/spectest"
)

const (
	gatewayURL = "http://gateway:8020"
	trialKey   = "gk_1234abcd_" + "sssssssssssssssssssssssssssssssssssssssssss"
)

// ── HarnessEnv ───────────────────────────────────────────────────────────

func TestEnvPointsEveryProviderAtTheGateway(t *testing.T) {
	defer spectest.Guard(t)
	env := runner.HarnessEnv(gatewayURL, trialKey, "claude-x", `{"t": 0}`, map[string]string{})
	for _, name := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY"} {
		if env[name] != trialKey {
			t.Errorf("%s = %q", name, env[name])
		}
	}
	wants := map[string]string{
		"ANTHROPIC_BASE_URL":  gatewayURL + "/anthropic",
		"OPENAI_BASE_URL":     gatewayURL + "/openai/v1",
		"OPENAI_API_BASE":     gatewayURL + "/openai/v1",
		"OPENROUTER_BASE_URL": gatewayURL + "/openrouter/api/v1",
		"AGENT_MODEL":         "claude-x",
	}
	for name, want := range runner.PathEnv {
		wants[name] = want
	}
	for name, want := range wants {
		if env[name] != want {
			t.Errorf("%s = %q, want %q", name, env[name], want)
		}
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(env["AGENT_PARAMS_JSON"]), &params); err != nil || !reflect.DeepEqual(params, map[string]any{"t": 0.0}) {
		t.Errorf("AGENT_PARAMS_JSON = %q", env["AGENT_PARAMS_JSON"])
	}
}

func TestRuntimeEnvCannotOverrideTheContract(t *testing.T) {
	defer spectest.Guard(t)
	sneaky := map[string]string{
		"ANTHROPIC_API_KEY": "sk-ant-real",
		"OPENAI_BASE_URL":   "https://api.openai.com/v1",
		"AGENT_OUT_DIR":     "/etc",
		"HARMLESS":          "kept",
	}
	env := runner.HarnessEnv(gatewayURL, trialKey, "m", "{}", sneaky)
	if env["ANTHROPIC_API_KEY"] != trialKey || !strings.HasPrefix(env["OPENAI_BASE_URL"], gatewayURL) {
		t.Fatal("a runtime must not replace a provider key or base URL")
	}
	if env["AGENT_OUT_DIR"] != runner.PathEnv["AGENT_OUT_DIR"] {
		t.Fatal("a runtime must not move a contract path")
	}
	if env["HARMLESS"] != "kept" {
		t.Fatal("other runtime variables are kept")
	}
}

// ── Classify ─────────────────────────────────────────────────────────────

func code(c int) *int { return &c }

func TestFailuresAreAttributed(t *testing.T) {
	cases := []struct {
		name   string
		exit   runner.Exit
		status string
		kind   string
	}{
		{"exit 0", runner.Exit{Code: code(0)}, "succeeded", ""},
		{"exit 1", runner.Exit{Code: code(1)}, "failed", "agent"},
		{"docker run failed", runner.Exit{Code: code(125)}, "failed", "infra"},
		{"command not found", runner.Exit{Code: code(127)}, "failed", "infra"},
		{"sandbox error", runner.Exit{SandboxError: "pull failed"}, "failed", "infra"},
		{"timeout", runner.Exit{TimedOut: true}, "failed", "timeout"},
		{"budget beats timeout", runner.Exit{TimedOut: true, BudgetExceeded: true}, "failed", "budget"},
		{"oom", runner.Exit{Code: code(137), OOMKilled: true}, "failed", "agent"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer spectest.Guard(t)
			outcome := runner.Classify(c.exit)
			if outcome.Status != c.status || outcome.FailureKind != c.kind {
				t.Fatalf("got (%q, %q), want (%q, %q)", outcome.Status, outcome.FailureKind, c.status, c.kind)
			}
			if c.exit.OOMKilled && !strings.Contains(strings.ToLower(outcome.Error), "memory") {
				t.Fatalf("an OOM error must say so: %q", outcome.Error)
			}
		})
	}
}

// ── sandbox policy ───────────────────────────────────────────────────────
// These fail by assertion, not by a stub: the sandbox already exists and
// just ignores the options. Delete each Pending line when you start step 3.

func policyArgs(t *testing.T, opts sandbox.CreateOptions) []string {
	t.Helper()
	opts.Workspace = filepath.Join(t.TempDir(), "ws")
	opts.Image = "img:1"
	sb, err := sandbox.NewDockerProvider().Create(opts)
	if err != nil {
		t.Fatal(err)
	}
	args, err := sb.(*sandbox.DockerSandbox).RunArgs([]string{"run.sh"})
	if err != nil {
		t.Fatal(err)
	}
	return args
}

func hasPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func TestNoNetworkByDefault(t *testing.T) {
	spectest.Pending(t, "step 3: apply network, runtime and labels in DockerSandbox.RunArgs")
	if args := policyArgs(t, sandbox.CreateOptions{}); !hasPair(args, "--network", "none") {
		t.Fatalf("args = %v", args)
	}
}

func TestNamedNetwork(t *testing.T) {
	spectest.Pending(t, "step 3: apply network, runtime and labels in DockerSandbox.RunArgs")
	args := policyArgs(t, sandbox.CreateOptions{Network: "trial-egress"})
	if !hasPair(args, "--network", "trial-egress") || hasPair(args, "--network", "none") {
		t.Fatalf("args = %v", args)
	}
}

func TestOCIRuntimeAndLabels(t *testing.T) {
	spectest.Pending(t, "step 3: apply network, runtime and labels in DockerSandbox.RunArgs")
	args := policyArgs(t, sandbox.CreateOptions{OCIRuntime: "runsc", Labels: map[string]string{"agent-orch.runner": "r1"}})
	if !hasPair(args, "--runtime", "runsc") || !hasPair(args, "--label", "agent-orch.runner=r1") {
		t.Fatalf("args = %v", args)
	}
}

func TestEnvFileInsideWorkspaceIsRefused(t *testing.T) {
	spectest.Pending(t, "step 3: refuse an env file inside the workspace in DockerProvider.Create")
	ws := filepath.Join(t.TempDir(), "ws")
	_, err := sandbox.NewDockerProvider().Create(sandbox.CreateOptions{
		Workspace: ws, Image: "img:1", EnvFile: filepath.Join(ws, ".env"),
	})
	var sbErr *sandbox.Error
	if !errors.As(err, &sbErr) {
		t.Fatalf("err = %v, want a sandbox.Error", err)
	}
}
