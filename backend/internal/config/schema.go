// Package config is the experiment file format and its loader.
//
// One YAML file describes one experiment: which tasks, which agents (a
// black-box CLI harness plus a model), how many seeds, the budget, and how to
// grade.
//
//	version: 1
//	name: swe-lite-localization
//	tasks: {source: dir, path: ./tasks, limit: 50}
//	agents:
//	  - name: aider
//	    runtime: aider
//	    models: [claude-sonnet-5-5, gpt-x]
//	seeds: 3
//	budget: {per_trial_usd: 2, total_usd: 300}
//	limits: {timeout: 30m, max_concurrency: 50}
//	graders:
//	  - {type: command, name: tests_pass, command: ["bash", "-lc", "pytest -q"]}
//
// agents x models x tasks x seeds expands into trials; see
// internal/experiments. Everything here is validated before anything is
// queued, so a typo fails at `orch validate`, not an hour into a run.
//
// The JSON names of these types are also the wire format: the CLI sends a
// spec to the API as JSON, and the database stores it as JSONB.
package config

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

// Seconds is a duration in seconds. In a file it may be a number (seconds)
// or a string like "90", "45s", "30m", "2h", "1500ms".
type Seconds float64

var durationRE = regexp.MustCompile(`^\s*(\d+(?:\.\d+)?)\s*(ms|s|m|h)?\s*$`)

var unitSeconds = map[string]float64{"ms": 0.001, "s": 1, "m": 60, "h": 3600, "": 1}

// ParseDuration returns seconds from a number or a duration string.
func ParseDuration(value any) (float64, error) {
	var seconds float64
	switch v := value.(type) {
	case float64:
		seconds = v
	case int:
		seconds = float64(v)
	case int64:
		seconds = float64(v)
	case string:
		m := durationRE.FindStringSubmatch(v)
		if m == nil {
			return 0, fmt.Errorf("not a duration: %q (use e.g. 90, 45s, 30m, 2h)", v)
		}
		n, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return 0, fmt.Errorf("not a duration: %q", v)
		}
		seconds = n * unitSeconds[m[2]]
	default:
		return 0, fmt.Errorf("not a duration: %v (use e.g. 90, 45s, 30m, 2h)", value)
	}
	if seconds <= 0 {
		return 0, fmt.Errorf("duration must be positive: %v", value)
	}
	return seconds, nil
}

func (s *Seconds) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	seconds, err := ParseDuration(raw)
	if err != nil {
		return err
	}
	*s = Seconds(seconds)
	return nil
}

// Source is a git repo checked out at an explicit ref, optionally narrowed
// to a path inside it.
//
// Isolated gives the sandbox the tree at Ref with a fresh one-commit .git:
// no other commit of the repo is reachable from it. A benchmark checks out
// the commit before a fix; without this, `git log --all` in the sandbox can
// show the fix itself.
type Source struct {
	Repo     string `json:"repo"`
	Ref      string `json:"ref"`
	Path     string `json:"path"`
	Isolated bool   `json:"isolated,omitempty"`
}

// RuntimeSpec is a black-box agent harness: an image whose entrypoint runs
// the agent.
//
// The harness reads its task from the paths in internal/runner/contract.go
// and talks to models only through the gateway base URLs it is handed.
type RuntimeSpec struct {
	Name    string            `json:"name"`
	Image   string            `json:"image"`
	Command []string          `json:"command"`
	Env     map[string]string `json:"env"`
	// Tenant secrets (by name) the harness needs besides model access, e.g.
	// a GitHub token for private repos. Model keys are never listed here:
	// the sandbox only ever gets a per-trial gateway key.
	Secrets  []string `json:"secrets"`
	CPUs     *float64 `json:"cpus"`
	Memory   *string  `json:"memory"`
	Platform *string  `json:"platform"`
}

// TaskSpec is one unit of work. Check is what the command grader runs
// afterwards.
type TaskSpec struct {
	ID       string         `json:"id"`
	Prompt   string         `json:"prompt"`
	Repo     *Source        `json:"repo"`
	Setup    []string       `json:"setup"`
	Check    []string       `json:"check"`
	Timeout  *Seconds       `json:"timeout"`
	Metadata map[string]any `json:"metadata"`
}

var taskIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// TaskSource says where the tasks come from.
//
//   - dir:    path/<task>/task.yaml (+ optional prompt.md next to it)
//   - jsonl:  one TaskSpec object per line
//   - inline: the items list right here
type TaskSource struct {
	Source  string     `json:"source"`
	Path    string     `json:"path"`
	Items   []TaskSpec `json:"items"`
	Limit   *int       `json:"limit"`
	Include []string   `json:"include"` // task id globs
}

func (t *TaskSource) UnmarshalJSON(data []byte) error {
	type plain TaskSource
	p := plain{Source: "dir"}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*t = TaskSource(p)
	return nil
}

// AgentSpec is a harness plus the models to try it with. Each model is its
// own variant.
type AgentSpec struct {
	Name    string   `json:"name"`
	Runtime string   `json:"runtime"`
	Models  []string `json:"models"`
	// Model is the shorthand `model: x` (or a list), which reads better than
	// `models: [x]` for the common case. Parsing folds it into Models.
	Model json.RawMessage   `json:"model,omitempty"`
	Env   map[string]string `json:"env"`
	// Free-form knobs passed to the harness as AGENT_PARAMS_JSON, e.g.
	// temperature.
	Params map[string]any `json:"params"`
}

type Budget struct {
	PerTrialUSD *float64 `json:"per_trial_usd"`
	TotalUSD    *float64 `json:"total_usd"`
}

type Limits struct {
	Timeout        Seconds `json:"timeout"`
	MaxConcurrency *int    `json:"max_concurrency"`
	// Glob on model name -> max concurrent trials using it (rate-limit guard).
	PerModel    map[string]int `json:"per_model"`
	MaxAttempts int            `json:"max_attempts"` // infra failures only
}

func defaultLimits() Limits { return Limits{Timeout: 1800, MaxAttempts: 3} }

func (l *Limits) UnmarshalJSON(data []byte) error {
	type plain Limits
	p := plain(defaultLimits())
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*l = Limits(p)
	return nil
}

type SandboxPolicy struct {
	// gateway-only: the sandbox can reach the LLM gateway and nothing else.
	// allowlist: gateway plus EgressAllow hosts (package registries, etc).
	Network     string   `json:"network"`
	EgressAllow []string `json:"egress_allow"`
	// OCI runtime; runsc (gVisor) is required for multi-tenant hosts.
	OCIRuntime *string `json:"oci_runtime"`
}

func defaultSandbox() SandboxPolicy { return SandboxPolicy{Network: "gateway-only"} }

func (s *SandboxPolicy) UnmarshalJSON(data []byte) error {
	type plain SandboxPolicy
	p := plain(defaultSandbox())
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*s = SandboxPolicy(p)
	return nil
}

type GraderSpec struct {
	// command: the check command exits 0. findings: the hunter's
	// out/findings.json parses (internal/hunt). poc: the verifier's PoC
	// fires the target's oracle (needs PoC).
	Type string `json:"type"`
	Name string `json:"name"`
	// Overrides the task's own Check when set.
	Command []string       `json:"command"`
	Timeout Seconds        `json:"timeout"`
	PoC     *PoCGraderSpec `json:"poc,omitempty"`
}

// PoCGraderSpec is what the PoC grader needs from a hunt's target. It lives
// in the experiment spec, never in a task, because tasks are staged into the
// agent's sandbox and FixedImage is the benchmark's answer.
type PoCGraderSpec struct {
	Image       string              `json:"image"`
	Platform    *string             `json:"platform,omitempty"`
	SourceRoot  string              `json:"source_root"`
	Entrypoints map[string][]string `json:"entrypoints"`
	Oracle      string              `json:"oracle"`
	Repeats     int                 `json:"repeats"`
	RunTimeout  Seconds             `json:"run_timeout"`
	// FixedImage, for a benchmark, runs the same PoC against the fix.
	FixedImage *string `json:"fixed_image,omitempty"`
}

// DefaultGraderTimeout applies when a grader doesn't set its own.
const DefaultGraderTimeout Seconds = 600

func (g *GraderSpec) UnmarshalJSON(data []byte) error {
	type plain GraderSpec
	p := plain{Timeout: DefaultGraderTimeout}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*g = GraderSpec(p)
	return nil
}

type ExperimentSpec struct {
	Version     int           `json:"version"`
	Name        string        `json:"name"`
	Description *string       `json:"description"`
	Tasks       TaskSource    `json:"tasks"`
	Agents      []AgentSpec   `json:"agents"`
	Runtimes    []RuntimeSpec `json:"runtimes"`
	Seeds       int           `json:"seeds"`
	Budget      Budget        `json:"budget"`
	Limits      Limits        `json:"limits"`
	Sandbox     SandboxPolicy `json:"sandbox"`
	Graders     []GraderSpec  `json:"graders"`
}

func (e *ExperimentSpec) UnmarshalJSON(data []byte) error {
	type plain ExperimentSpec
	p := plain{Version: 1, Seeds: 1, Limits: defaultLimits(), Sandbox: defaultSandbox()}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*e = ExperimentSpec(p)
	return nil
}
