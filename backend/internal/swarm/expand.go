package swarm

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"text/template"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
)

// Phases, in order, and the terminal states.
const (
	PhaseDiscover  = "discover"
	PhaseVerify    = "verify"
	PhaseReplay    = "replay"
	PhaseDone      = "done"
	PhaseFailed    = "failed"
	PhaseCancelled = "cancelled"
)

// Active reports whether a swarm in this phase still has work running.
func Active(phase string) bool {
	return phase == PhaseDiscover || phase == PhaseVerify || phase == PhaseReplay
}

// Grader names.
const (
	GraderPoCRuns = "poc_runs" // verify: the agent's own PoC, in its own workspace (a signal only)
	GraderReplay  = "poc"      // replay: the PoC in a clean checkout (the verdict)
)

// SwarmPhaseEnv tells a harness which phase it is running; harnesses driven
// by the prompt alone can ignore it.
const SwarmPhaseEnv = "SWARM_PHASE"

//go:embed prompts/*.md
var promptFiles embed.FS

var prompts = template.Must(template.New("").ParseFS(promptFiles, "prompts/*.md"))

func render(name string, data any) (string, error) {
	var b bytes.Buffer
	if err := prompts.ExecuteTemplate(&b, name, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

// Task ids, which also tie trials back to groups.
func verifyTaskID(group uuid.UUID) string      { return "g-" + group.String() }
func vulnReplayTaskID(group uuid.UUID) string  { return "vuln-" + group.String() }
func fixedReplayTaskID(group uuid.UUID) string { return "fixed-" + group.String() }

func experimentName(spec *config.SwarmSpec, phase string) string {
	return spec.Name + "/" + phase
}

func (s *Swarmlike) source(ref string) *config.Source {
	return &config.Source{Repo: s.Target.Repo, Ref: ref, Path: s.Target.Path}
}

// Swarmlike lets the expansion helpers hang off a spec without exporting
// methods on config.SwarmSpec.
type Swarmlike struct{ *config.SwarmSpec }

// DiscoverExperiment is one task per scope, each run `replicas` times (as
// seeds): the same prompt, different samples.
func DiscoverExperiment(spec *config.SwarmSpec) (*config.ExperimentSpec, []config.TaskSpec, error) {
	s := Swarmlike{spec}
	tasks := make([]config.TaskSpec, 0, len(spec.Scopes))
	for _, sc := range spec.Scopes {
		prompt, err := render("discover.md", map[string]any{
			"Commit": spec.Target.Commit, "ScopeID": sc.ID, "Focus": sc.Focus, "Instructions": spec.Instructions,
			"Minutes": minutes(spec.Limits.Timeout),
		})
		if err != nil {
			return nil, nil, err
		}
		tasks = append(tasks, config.TaskSpec{
			ID:       sc.ID,
			Prompt:   prompt,
			Repo:     s.source(spec.Target.Commit),
			Metadata: map[string]any{"swarm_phase": PhaseDiscover, "scope": sc.ID},
		})
	}
	exp := s.baseExperiment(PhaseDiscover, spec.Model, spec.Replicas, spec.Budget.PerTrialUSD, spec.Limits.Timeout)
	return finish(exp, tasks)
}

// VerifyItem is one group to verify.
type VerifyItem struct {
	GroupID uuid.UUID
	Finding Finding
	Reports int // findings merged into the group
}

// VerifyExperiment is one task per group; its grader runs the agent's PoC in
// the agent's own workspace, which says whether the agent got that far.
// (The replay phase decides whether the PoC is believed.)
func VerifyExperiment(spec *config.SwarmSpec, items []VerifyItem) (*config.ExperimentSpec, []config.TaskSpec, error) {
	s := Swarmlike{spec}
	timeout := spec.Limits.Timeout
	if spec.Verify.Timeout != nil {
		timeout = *spec.Verify.Timeout
	}
	tasks := make([]config.TaskSpec, 0, len(items))
	for _, it := range items {
		fj, err := json.MarshalIndent(it.Finding, "", "  ")
		if err != nil {
			return nil, nil, err
		}
		prompt, err := render("verify.md", map[string]any{
			"Commit": spec.Target.Commit, "FindingJSON": string(fj), "Reports": it.Reports,
			"Minutes": minutes(timeout),
		})
		if err != nil {
			return nil, nil, err
		}
		tasks = append(tasks, config.TaskSpec{
			ID:       verifyTaskID(it.GroupID),
			Prompt:   prompt,
			Repo:     s.source(spec.Target.Commit),
			Metadata: map[string]any{"swarm_phase": PhaseVerify, "group_id": it.GroupID.String()},
		})
	}
	model := spec.Verify.Model
	if model == "" {
		model = spec.Model
	}
	budget := spec.Verify.PerTrialUSD
	if budget == nil {
		budget = spec.Budget.PerTrialUSD
	}
	exp := s.baseExperiment(PhaseVerify, model, 1, budget, timeout)
	exp.Graders = []config.GraderSpec{{
		Type:    "command",
		Name:    GraderPoCRuns,
		Command: []string{"bash", "-c", "cd /workspace/repo && test -f /workspace/out/poc/run.sh && bash /workspace/out/poc/run.sh"},
		Timeout: graderTimeout(timeout),
	}}
	return finish(exp, tasks)
}

// ReplayItem is one group's PoC to replay.
type ReplayItem struct {
	GroupID uuid.UUID
	PoC     map[string]string // path under poc/ -> content
}

// replayCheck runs the staged PoC from a clean checkout.
var replayCheck = []string{"bash", "-c", "cd /workspace/repo && bash /workspace/task/files/poc/" + PoCScript}

// ReplayExperiment reruns each PoC with no agent and no model: the "agent"
// is `true`, and the PoC runs as the task's check, in a fresh checkout of
// target.commit and, when set, of target.fixed_commit. No network at all.
func ReplayExperiment(spec *config.SwarmSpec, items []ReplayItem) (*config.ExperimentSpec, []config.TaskSpec, error) {
	s := Swarmlike{spec}
	var tasks []config.TaskSpec
	for _, it := range items {
		files := make(map[string]string, len(it.PoC))
		for name, content := range it.PoC {
			files["poc/"+name] = content
		}
		refs := []struct{ id, ref, which string }{{vulnReplayTaskID(it.GroupID), spec.Target.Commit, "vulnerable"}}
		if spec.Target.FixedCommit != "" {
			refs = append(refs, struct{ id, ref, which string }{fixedReplayTaskID(it.GroupID), spec.Target.FixedCommit, "fixed"})
		}
		for _, r := range refs {
			tasks = append(tasks, config.TaskSpec{
				ID:       r.id,
				Prompt:   fmt.Sprintf("Replay the proof of concept for finding group %s at the %s commit (%s).", it.GroupID, r.which, r.ref),
				Repo:     s.source(r.ref),
				Check:    replayCheck,
				Files:    files,
				Metadata: map[string]any{"swarm_phase": PhaseReplay, "group_id": it.GroupID.String(), "commit": r.which},
			})
		}
	}
	timeout := spec.Limits.Timeout
	if spec.Verify.Timeout != nil {
		timeout = *spec.Verify.Timeout
	}
	exp := s.baseExperiment(PhaseReplay, "none", 1, nil, timeout)
	rt := exp.Runtimes[0]
	rt.Name = spec.Runtime.Name + "-replay"
	rt.Command = []string{"true"}
	rt.Secrets = []string{}
	exp.Runtimes = []config.RuntimeSpec{rt}
	exp.Agents[0].Runtime = rt.Name
	exp.Agents[0].Name = "replay"
	exp.Sandbox = config.SandboxPolicy{Network: "none", EgressAllow: []string{}, OCIRuntime: spec.Sandbox.OCIRuntime}
	exp.Graders = []config.GraderSpec{{Type: "command", Name: GraderReplay, Command: []string{}, Timeout: graderTimeout(timeout)}}
	return finish(exp, tasks)
}

// minutes is a time limit as the prompts state it: whole minutes, rounded
// down so an agent never thinks it has longer than it does, and at least 1.
func minutes(timeout config.Seconds) int {
	return max(1, int(float64(timeout)/60))
}

func graderTimeout(timeout config.Seconds) config.Seconds {
	if timeout <= 0 || timeout > config.DefaultGraderTimeout {
		return config.DefaultGraderTimeout
	}
	return timeout
}

func (s Swarmlike) baseExperiment(phase, model string, seeds int, perTrial *float64, timeout config.Seconds) *config.ExperimentSpec {
	limits := s.Limits
	limits.Timeout = timeout
	desc := fmt.Sprintf("Swarm %s, %s phase: %s at %s", s.Name, phase, s.Target.Repo, s.Target.Commit)
	return &config.ExperimentSpec{
		Version:     1,
		Name:        experimentName(s.SwarmSpec, phase),
		Description: &desc,
		Runtimes:    []config.RuntimeSpec{s.Runtime},
		Agents: []config.AgentSpec{{
			Name:    s.Runtime.Name,
			Runtime: s.Runtime.Name,
			Models:  []string{model},
			Env:     map[string]string{SwarmPhaseEnv: phase},
			Params:  map[string]any{},
		}},
		Seeds:   seeds,
		Budget:  config.Budget{PerTrialUSD: perTrial},
		Limits:  limits,
		Sandbox: s.Sandbox,
		Graders: []config.GraderSpec{},
	}
}

// finish puts the tasks inline and runs the result through the same
// validation a submitted file gets, so a swarm can never queue an
// experiment the API would have refused.
func finish(exp *config.ExperimentSpec, tasks []config.TaskSpec) (*config.ExperimentSpec, []config.TaskSpec, error) {
	exp.Tasks = config.TaskSource{Source: "inline", Items: tasks}
	raw, err := json.Marshal(exp)
	if err != nil {
		return nil, nil, err
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, nil, err
	}
	parsed, err := config.ParseExperiment(data, exp.Name)
	if err != nil {
		return nil, nil, err
	}
	return parsed, parsed.Tasks.Items, nil
}
