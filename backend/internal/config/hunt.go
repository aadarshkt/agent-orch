package config

// The hunt file format (docs/HUNT_BUILD_GUIDE.md, step 2). One YAML file
// describes one vulnerability hunt: the target at one commit, the focuses
// the swarm splits the work by, the hunters, how verification runs, and the
// money it may spend.
//
//	version: 1
//	name: toy-heap-overflow
//	target:
//	  repo: ./toy.git           # resolved against the file by LoadHunt
//	  ref: d370224...           # a full commit id, never a branch
//	  image: target-toy:vuln    # the sanitizer build the PoC grader runs
//	  source_root: /src/toy     # where that build's source is, for frames
//	  entrypoints: {toyparse: ["/opt/target/bin/toyparse", "{input}"]}
//	  oracle: sanitizer
//	benchmark: {id: toy-1, fixed_ref: bb08cbf..., fixed_image: target-toy:fixed,
//	            locations: [{file: src/record.c, function: parse_record}]}
//	focuses: [{id: parser-memory, prompt: "..."}]
//	runtimes: [...]
//	hunters: [{name: fake, runtime: fake-hunter, models: [fake-a]}]
//	seeds: 1
//	verify: {runtime: fake-verifier, model: fake-a, repeats: 3}
//	budget: {per_trial_usd: 2, hunt_usd: 40, verify_usd: 20}

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type HuntSpec struct {
	Version     int            `json:"version"`
	Name        string         `json:"name"`
	Description *string        `json:"description"`
	Target      HuntTarget     `json:"target"`
	Benchmark   *HuntBenchmark `json:"benchmark"`
	Focuses     []HuntFocus    `json:"focuses"`
	Runtimes    []RuntimeSpec  `json:"runtimes"`
	Hunters     []AgentSpec    `json:"hunters"`
	Seeds       int            `json:"seeds"`
	Verify      HuntVerify     `json:"verify"`
	Budget      HuntBudget     `json:"budget"`
	Limits      Limits         `json:"limits"`
	Sandbox     SandboxPolicy  `json:"sandbox"`
}

// HuntTarget is the code under test, and how a PoC for it is run.
//
// Hunters and verifiers run in their own runtime images (an agent plus the
// target's toolchain); Image is only what the PoC grader runs a PoC in.
type HuntTarget struct {
	Repo     string  `json:"repo"`
	Ref      string  `json:"ref"`
	Image    string  `json:"image"`
	Platform *string `json:"platform"`
	// SourceRoot is where Image's build has its source: a sanitizer frame
	// under it is in the target's own code.
	SourceRoot string `json:"source_root"`
	// Entrypoints are the commands a PoC may run, by name. "{input}" in an
	// argument becomes the PoC's input file.
	Entrypoints map[string][]string `json:"entrypoints"`
	// Oracle is the signal that counts as "the PoC worked": sanitizer (an
	// ASan/UBSan report in the target's code) or crash (killed by a fatal
	// signal). The PoC never chooses it.
	Oracle string `json:"oracle"`
}

// HuntBenchmark is the known answer for a target whose vulnerability has
// been fixed. Only the PoC grader and the report use it; hunters and
// verifiers never see it.
type HuntBenchmark struct {
	ID         string              `json:"id"`
	FixedRef   string              `json:"fixed_ref"`
	FixedImage string              `json:"fixed_image"`
	Locations  []BenchmarkLocation `json:"locations"`
}

type BenchmarkLocation struct {
	File     string `json:"file"`
	Function string `json:"function"`
}

// HuntFocus is one slice of the work: a subsystem, an entry point or a bug
// class. Each becomes one hunt task.
type HuntFocus struct {
	ID     string `json:"id"`
	Prompt string `json:"prompt"`
}

type HuntVerify struct {
	Runtime string            `json:"runtime"`
	Model   string            `json:"model"`
	Env     map[string]string `json:"env"`
	Params  map[string]any    `json:"params"`
	// Repeats is how many times the PoC grader runs a PoC on each commit.
	Repeats int `json:"repeats"`
	// RunTimeout bounds one PoC run.
	RunTimeout Seconds `json:"run_timeout"`
}

// HuntBudget caps spending. Each trial's gateway key enforces PerTrialUSD;
// HuntUSD and VerifyUSD are checked against the worst case (trials x
// PerTrialUSD) before anything is queued, so they hold without any
// accounting at run time.
type HuntBudget struct {
	PerTrialUSD *float64 `json:"per_trial_usd"`
	HuntUSD     *float64 `json:"hunt_usd"`
	VerifyUSD   *float64 `json:"verify_usd"`
}

func (h *HuntSpec) UnmarshalJSON(data []byte) error {
	type plain HuntSpec
	p := plain{Version: 1, Seeds: 1, Limits: defaultLimits(), Sandbox: defaultSandbox()}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*h = HuntSpec(p)
	return nil
}

func (v *HuntVerify) UnmarshalJSON(data []byte) error {
	type plain HuntVerify
	p := plain{Repeats: 3, RunTimeout: 60}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*v = HuntVerify(p)
	return nil
}

// Oracles a hunt target may use.
const (
	OracleSanitizer = "sanitizer"
	OracleCrash     = "crash"
)

// InputPlaceholder is replaced by the PoC's input file in an entrypoint.
const InputPlaceholder = "{input}"

var (
	shaRE        = regexp.MustCompile(`^[0-9a-f]{40}$`)
	entrypointRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// ParseHunt validates a hunt from decoded YAML or JSON.
func ParseHunt(data any, where string) (*HuntSpec, error) {
	var spec HuntSpec
	if err := decodeStrict(data, where, &spec); err != nil {
		return nil, err
	}
	var errs fieldErrors
	spec.normalize(&errs)
	spec.validate(&errs)
	if len(errs) > 0 {
		return nil, formatErrors(where, errs)
	}
	return &spec, nil
}

// LoadHunt reads and validates a hunt file. A target repo given as a
// relative path ("./toy.git") resolves against the file's directory, so a
// hunt folder can carry its own fixture repo.
func LoadHunt(path string) (*HuntSpec, error) {
	data, err := readYAML(path)
	if err != nil {
		return nil, err
	}
	if root, ok := data.(map[string]any); ok {
		if target, ok := root["target"].(map[string]any); ok {
			if repo, ok := target["repo"].(string); ok && isRelativePath(repo) {
				abs, err := filepath.Abs(filepath.Join(filepath.Dir(path), repo))
				if err != nil {
					return nil, errorf("%s: target.repo: %v", path, err)
				}
				if _, err := os.Stat(abs); err != nil {
					return nil, errorf("%s: target.repo: %s: %v (run the target's build.sh first?)", path, abs, pathErrorReason(err))
				}
				target["repo"] = abs
			}
		}
	}
	return ParseHunt(data, path)
}

func isRelativePath(repo string) bool {
	return strings.HasPrefix(repo, "./") || strings.HasPrefix(repo, "../")
}

func (h *HuntSpec) normalize(errs *fieldErrors) {
	for i := range h.Hunters {
		h.Hunters[i].normalize(join("hunters", strconv.Itoa(i)), errs)
	}
	for i := range h.Runtimes {
		h.Runtimes[i].normalize()
	}
	if h.Focuses == nil {
		h.Focuses = []HuntFocus{}
	}
	if h.Hunters == nil {
		h.Hunters = []AgentSpec{}
	}
	if h.Runtimes == nil {
		h.Runtimes = []RuntimeSpec{}
	}
	if h.Target.Entrypoints == nil {
		h.Target.Entrypoints = map[string][]string{}
	}
	if h.Verify.Env == nil {
		h.Verify.Env = map[string]string{}
	}
	if h.Verify.Params == nil {
		h.Verify.Params = map[string]any{}
	}
	if h.Limits.PerModel == nil {
		h.Limits.PerModel = map[string]int{}
	}
	if h.Sandbox.EgressAllow == nil {
		h.Sandbox.EgressAllow = []string{}
	}
	if h.Benchmark != nil && h.Benchmark.Locations == nil {
		h.Benchmark.Locations = []BenchmarkLocation{}
	}
}

func (h *HuntSpec) validate(errs *fieldErrors) {
	if h.Version != 1 {
		errs.add("version", "only version 1 is supported")
	}
	if h.Name == "" {
		errs.add("name", "field required")
	}

	t := h.Target
	if t.Repo == "" {
		errs.add("target.repo", "field required")
	} else if isRelativePath(t.Repo) {
		errs.add("target.repo", "a relative path only works in a file loaded with `orch hunt` (it resolves against the file)")
	}
	if !shaRE.MatchString(t.Ref) {
		errs.add("target.ref", "must be a full 40-character commit id: a branch or tag can move under a running hunt")
	}
	if t.Image == "" {
		errs.add("target.image", "field required")
	}
	if len(t.Entrypoints) == 0 {
		errs.add("target.entrypoints", "at least one entrypoint is required")
	}
	for name, command := range t.Entrypoints {
		loc := join("target.entrypoints", name)
		if !entrypointRE.MatchString(name) {
			errs.add(loc, "entrypoint names are 1-64 chars of [a-z0-9_-]")
		}
		if len(command) == 0 {
			errs.add(loc, "command required")
			continue
		}
		hasInput := false
		for _, arg := range command {
			hasInput = hasInput || strings.Contains(arg, InputPlaceholder)
		}
		if !hasInput {
			errs.add(loc, "the command must take the PoC input as %s", InputPlaceholder)
		}
	}
	switch t.Oracle {
	case OracleSanitizer:
		if !strings.HasPrefix(t.SourceRoot, "/") {
			errs.add("target.source_root", "the sanitizer oracle needs the absolute path of the target's source in its image")
		}
	case OracleCrash:
	case "canary":
		errs.add("target.oracle", "the canary oracle is not built yet; use sanitizer or crash")
	case "":
		errs.add("target.oracle", "field required (sanitizer or crash)")
	default:
		errs.add("target.oracle", "must be one of sanitizer, crash")
	}

	if b := h.Benchmark; b != nil {
		if b.ID == "" {
			errs.add("benchmark.id", "field required")
		}
		if !shaRE.MatchString(b.FixedRef) {
			errs.add("benchmark.fixed_ref", "must be a full 40-character commit id")
		} else if b.FixedRef == t.Ref {
			errs.add("benchmark.fixed_ref", "must differ from target.ref")
		}
		if b.FixedImage == "" {
			errs.add("benchmark.fixed_image", "field required")
		} else if b.FixedImage == t.Image {
			errs.add("benchmark.fixed_image", "must differ from target.image")
		}
		if len(b.Locations) == 0 {
			errs.add("benchmark.locations", "at least one location is required")
		}
		for i, l := range b.Locations {
			if l.File == "" {
				errs.add(join("benchmark.locations", strconv.Itoa(i))+".file", "field required")
			}
		}
		// The fixed build is the answer: no agent may run in it.
		for i, r := range h.Runtimes {
			if b.FixedImage != "" && r.Image == b.FixedImage {
				errs.add(join("runtimes", strconv.Itoa(i))+".image", "is the benchmark's fixed image; agents must never run in it")
			}
		}
	}

	if len(h.Focuses) == 0 {
		errs.add("focuses", "at least one focus is required")
	}
	for i, f := range h.Focuses {
		loc := join("focuses", strconv.Itoa(i))
		if !taskIDRE.MatchString(f.ID) {
			errs.add(join(loc, "id"), "focus ids are 1-128 chars of [A-Za-z0-9_.-], starting with a letter or digit")
		}
		if strings.TrimSpace(f.Prompt) == "" {
			errs.add(join(loc, "prompt"), "field required")
		}
	}

	if len(h.Hunters) == 0 {
		errs.add("hunters", "at least one hunter is required")
	}
	for i, a := range h.Hunters {
		loc := join("hunters", strconv.Itoa(i))
		if a.Name == "" {
			errs.add(join(loc, "name"), "field required")
		}
		if a.Runtime == "" {
			errs.add(join(loc, "runtime"), "field required")
		}
		if len(a.Models) == 0 {
			errs.add(join(loc, "models"), "at least one model is required")
		}
	}
	for i, r := range h.Runtimes {
		loc := join("runtimes", strconv.Itoa(i))
		if r.Name == "" {
			errs.add(join(loc, "name"), "field required")
		}
		if r.Image == "" {
			errs.add(join(loc, "image"), "field required")
		}
	}
	if h.Seeds < 1 || h.Seeds > 100 {
		errs.add("seeds", "must be between 1 and 100")
	}

	if h.Verify.Runtime == "" {
		errs.add("verify.runtime", "field required")
	}
	if h.Verify.Model == "" {
		errs.add("verify.model", "field required")
	}
	if h.Verify.Repeats < 1 || h.Verify.Repeats > 10 {
		errs.add("verify.repeats", "must be between 1 and 10")
	}

	for _, b := range []struct {
		loc string
		v   *float64
	}{{"budget.per_trial_usd", h.Budget.PerTrialUSD}, {"budget.hunt_usd", h.Budget.HuntUSD}, {"budget.verify_usd", h.Budget.VerifyUSD}} {
		if b.v != nil && *b.v <= 0 {
			errs.add(b.loc, "must be greater than 0")
		}
	}
	if (h.Budget.HuntUSD != nil || h.Budget.VerifyUSD != nil) && h.Budget.PerTrialUSD == nil {
		errs.add("budget.per_trial_usd", "required with hunt_usd or verify_usd: the caps are checked against trials x per_trial_usd")
	}
	if h.Budget.PerTrialUSD != nil && h.Budget.HuntUSD != nil {
		variants := 0
		for _, a := range h.Hunters {
			variants += len(a.Models)
		}
		trials := len(h.Focuses) * variants * h.Seeds
		if worst := float64(trials) * *h.Budget.PerTrialUSD; worst > *h.Budget.HuntUSD+1e-9 {
			errs.add("budget.hunt_usd", "%d hunt trials x $%g per trial = $%g, over the cap of $%g",
				trials, *h.Budget.PerTrialUSD, worst, *h.Budget.HuntUSD)
		}
	}

	if h.Limits.MaxConcurrency != nil && *h.Limits.MaxConcurrency < 1 {
		errs.add("limits.max_concurrency", "must be at least 1")
	}
	if h.Limits.MaxAttempts < 1 {
		errs.add("limits.max_attempts", "must be at least 1")
	}
	switch h.Sandbox.Network {
	case "gateway-only", "allowlist", "none":
	default:
		errs.add("sandbox.network", "must be one of gateway-only, allowlist, none")
	}

	for _, group := range []struct {
		label string
		names []string
	}{
		{"focus", namesOf(h.Focuses, func(f HuntFocus) string { return f.ID })},
		{"hunter", namesOf(h.Hunters, func(a AgentSpec) string { return a.Name })},
		{"runtime", namesOf(h.Runtimes, func(r RuntimeSpec) string { return r.Name })},
	} {
		if dupes := duplicates(group.names); len(dupes) > 0 {
			errs.add("(root)", "duplicate %s names: %s", group.label, strings.Join(dupes, ", "))
		}
	}
}

// HuntTrials is how many hunt trials the spec expands into.
func (h *HuntSpec) HuntTrials() int {
	variants := 0
	for _, a := range h.Hunters {
		variants += len(a.Models)
	}
	return len(h.Focuses) * variants * h.Seeds
}

// MaxVerified is how many issues the verify budget pays for; -1 means no
// cap.
func (h *HuntSpec) MaxVerified() int {
	if h.Budget.VerifyUSD == nil || h.Budget.PerTrialUSD == nil {
		return -1
	}
	return int(*h.Budget.VerifyUSD / *h.Budget.PerTrialUSD + 1e-9)
}
