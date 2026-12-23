package config

// The swarm file format: one repository at one commit, many scoped agents
// hunting for vulnerabilities in it.
//
//	version: 1
//	kind: swarm
//	name: toy-path-traversal
//	target:
//	  repo: https://github.com/org/lib
//	  commit: 1a2b3c          # what the agents audit
//	  fixed_commit: 4d5e6f    # optional: a known fix, to check the swarm
//	runtime: {name: claude-code, image: agent-orch-claude-code:latest}
//	model: claude-sonnet-5-5
//	scopes: [path-traversal, injection, {id: auth, focus: "session handling in auth/"}]
//	replicas: 3
//	budget: {per_trial_usd: 2}
//	limits: {timeout: 30m, max_concurrency: 20}
//	verify: {timeout: 20m, per_trial_usd: 1}
//
// internal/swarm turns it into three ordinary experiments: discovery
// (scopes x replicas), verification (one per deduplicated finding) and
// replay (each proof-of-concept rerun in a clean checkout, and at the fix).

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

// SwarmTarget is the code under audit.
type SwarmTarget struct {
	Repo string `json:"repo"`
	// Commit is any ref git can fetch: a sha, tag or branch.
	Commit string `json:"commit"`
	// FixedCommit, when set, is where the vulnerability is known to be
	// fixed: every proof-of-concept is replayed there too, and a confirmed
	// finding whose PoC stops working at it is the known vulnerability.
	FixedCommit string `json:"fixed_commit"`
	// Path narrows the checkout to a subdirectory.
	Path string `json:"path"`
}

// ScopeSpec is one slice of the audit. In a file it may be a bare string
// (a built-in scope id) or {id, focus}.
type ScopeSpec struct {
	ID    string `json:"id"`
	Focus string `json:"focus"`
}

func (s *ScopeSpec) UnmarshalJSON(data []byte) error {
	var id string
	if json.Unmarshal(data, &id) == nil {
		*s = ScopeSpec{ID: id}
		return nil
	}
	type plain ScopeSpec
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*s = ScopeSpec(p)
	return nil
}

// BuiltinScopes are the scopes a swarm audits when its file lists none, and
// the focus text a bare scope id gets.
var BuiltinScopes = []ScopeSpec{
	{"path-traversal", "Path traversal and arbitrary file read/write: user-controlled paths, archive extraction (zip slip), symlinks, unsafe joins."},
	{"injection", "Injection: OS command injection, SQL injection, template injection, eval/exec of untrusted input, unsafe YAML/pickle loading."},
	{"deserialization", "Unsafe deserialization and object construction from untrusted data (pickle, yaml.load, marshal, custom decoders)."},
	{"ssrf", "Server-side request forgery and unsafe URL handling: user-controlled URLs fetched by the server, redirects, scheme confusion."},
	{"authz", "Authentication and authorization flaws: missing checks, privilege escalation, insecure defaults, token/session handling."},
	{"redos", "Denial of service: catastrophic regular expressions (ReDoS), unbounded recursion, decompression bombs, unbounded allocation."},
}

// BuiltinFocus returns the focus text of a built-in scope id ("" if none).
func BuiltinFocus(id string) string {
	for _, s := range BuiltinScopes {
		if s.ID == id {
			return s.Focus
		}
	}
	return ""
}

// SwarmVerify configures the verification phase.
type SwarmVerify struct {
	Timeout     *Seconds `json:"timeout"`
	PerTrialUSD *float64 `json:"per_trial_usd"`
	// Model for the verifying agent; the swarm's model when empty.
	Model string `json:"model"`
}

type SwarmSpec struct {
	Version     int           `json:"version"`
	Kind        string        `json:"kind"`
	Name        string        `json:"name"`
	Description *string       `json:"description"`
	Target      SwarmTarget   `json:"target"`
	Runtime     RuntimeSpec   `json:"runtime"`
	Model       string        `json:"model"`
	Scopes      []ScopeSpec   `json:"scopes"`
	Replicas    int           `json:"replicas"`
	Budget      Budget        `json:"budget"`
	Limits      Limits        `json:"limits"`
	Sandbox     SandboxPolicy `json:"sandbox"`
	Verify      SwarmVerify   `json:"verify"`
	// Instructions are appended to every discovery prompt (e.g. "the
	// public API is in lib/api.py").
	Instructions string `json:"instructions"`
}

func (s *SwarmSpec) UnmarshalJSON(data []byte) error {
	type plain SwarmSpec
	p := plain{Version: 1, Replicas: 1, Limits: defaultLimits(), Sandbox: defaultSandbox()}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*s = SwarmSpec(p)
	return nil
}

// MaxSwarmDiscoveryTrials bounds scopes x replicas.
const MaxSwarmDiscoveryTrials = 500

var scopeIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// IsSwarm reports whether decoded YAML/JSON declares kind: swarm.
func IsSwarm(data any) bool {
	obj, ok := data.(map[string]any)
	return ok && obj["kind"] == "swarm"
}

// ParseSwarm validates a swarm from decoded YAML or JSON.
func ParseSwarm(data any, where string) (*SwarmSpec, error) {
	var spec SwarmSpec
	if err := decodeStrict(data, where, &spec); err != nil {
		return nil, err
	}
	var errs fieldErrors
	spec.normalize()
	spec.validate(&errs)
	if len(errs) > 0 {
		return nil, formatErrors(where, errs)
	}
	return &spec, nil
}

// LoadSwarm reads and validates a swarm file.
func LoadSwarm(path string) (*SwarmSpec, error) {
	data, err := readYAML(path)
	if err != nil {
		return nil, err
	}
	return ParseSwarm(data, path)
}

// LoadAny reads a YAML file and says whether it is a swarm; exactly one of
// the returned specs is non-nil.
func LoadAny(path string) (*ExperimentSpec, *SwarmSpec, error) {
	data, err := readYAML(path)
	if err != nil {
		return nil, nil, err
	}
	if IsSwarm(data) {
		s, err := ParseSwarm(data, path)
		return nil, s, err
	}
	e, err := ParseExperiment(data, path)
	return e, nil, err
}

func (s *SwarmSpec) normalize() {
	s.Runtime.normalize()
	if len(s.Scopes) == 0 {
		s.Scopes = append([]ScopeSpec(nil), BuiltinScopes...)
	}
	for i := range s.Scopes {
		if s.Scopes[i].Focus == "" {
			s.Scopes[i].Focus = BuiltinFocus(s.Scopes[i].ID)
		}
	}
	if s.Limits.PerModel == nil {
		s.Limits.PerModel = map[string]int{}
	}
	if s.Sandbox.EgressAllow == nil {
		s.Sandbox.EgressAllow = []string{}
	}
}

func (s *SwarmSpec) validate(errs *fieldErrors) {
	if s.Version != 1 {
		errs.add("version", "only version 1 is supported")
	}
	if s.Kind != "swarm" {
		errs.add("kind", "must be \"swarm\"")
	}
	if s.Name == "" {
		errs.add("name", "field required")
	}
	if s.Target.Repo == "" {
		errs.add("target.repo", "field required")
	}
	if s.Target.Commit == "" {
		errs.add("target.commit", "field required")
	}
	if s.Target.FixedCommit != "" && s.Target.FixedCommit == s.Target.Commit {
		errs.add("target.fixed_commit", "must differ from target.commit")
	}
	if s.Runtime.Name == "" {
		errs.add("runtime.name", "field required")
	}
	if s.Runtime.Image == "" {
		errs.add("runtime.image", "field required")
	}
	if s.Model == "" {
		errs.add("model", "field required")
	}
	seen := map[string]bool{}
	for i, sc := range s.Scopes {
		loc := join("scopes", strconv.Itoa(i))
		if !scopeIDRE.MatchString(sc.ID) {
			errs.add(join(loc, "id"), "scope id must be 1-64 chars of [a-z0-9_-], starting with a letter or digit")
		}
		if sc.Focus == "" {
			errs.add(join(loc, "focus"), "%q is not a built-in scope, so it needs a focus", sc.ID)
		}
		if seen[sc.ID] {
			errs.add(join(loc, "id"), "duplicate scope %q", sc.ID)
		}
		seen[sc.ID] = true
	}
	if s.Replicas < 1 || s.Replicas > 50 {
		errs.add("replicas", "must be between 1 and 50")
	}
	if n := len(s.Scopes) * s.Replicas; n > MaxSwarmDiscoveryTrials {
		errs.add("(root)", "%d scopes x %d replicas = %d discovery trials; the limit is %d",
			len(s.Scopes), s.Replicas, n, MaxSwarmDiscoveryTrials)
	}
	if s.Budget.PerTrialUSD != nil && *s.Budget.PerTrialUSD <= 0 {
		errs.add("budget.per_trial_usd", "must be greater than 0")
	}
	if s.Budget.TotalUSD != nil && *s.Budget.TotalUSD <= 0 {
		errs.add("budget.total_usd", "must be greater than 0")
	}
	if s.Verify.PerTrialUSD != nil && *s.Verify.PerTrialUSD <= 0 {
		errs.add("verify.per_trial_usd", "must be greater than 0")
	}
	if s.Limits.MaxConcurrency != nil && *s.Limits.MaxConcurrency < 1 {
		errs.add("limits.max_concurrency", "must be at least 1")
	}
	if s.Limits.MaxAttempts < 1 {
		errs.add("limits.max_attempts", "must be at least 1")
	}
	switch s.Sandbox.Network {
	case "gateway-only", "none":
	default:
		errs.add("sandbox.network", "must be gateway-only or none (the agents need nothing else)")
	}
}

// DiscoveryTrials is scopes x replicas.
func (s *SwarmSpec) DiscoveryTrials() int { return len(s.Scopes) * s.Replicas }

func (s *SwarmSpec) String() string {
	return fmt.Sprintf("%s: %s@%s, %d scopes x %d replicas", s.Name, s.Target.Repo, s.Target.Commit, len(s.Scopes), s.Replicas)
}
