package hunt

// A hunt's phases are ordinary experiments: this file builds them from a
// HuntSpec. The runner, leases, gateway keys and traces don't know they are
// running a hunt.

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
)

//go:embed prompts/*.md
var promptFiles embed.FS

var prompts = template.Must(template.New("").Funcs(template.FuncMap{"join": strings.Join}).
	ParseFS(promptFiles, "prompts/*.md"))

// Grader names in the experiments a hunt submits.
const (
	FindingsGrader = "findings"
	PoCGrader      = "poc"
)

// HuntExperiment is the hunting phase: one task per focus, run by every
// hunter model and seed, each graded by the findings grader.
func HuntExperiment(spec *config.HuntSpec) (*config.ExperimentSpec, []config.TaskSpec, error) {
	tasks := make([]config.TaskSpec, 0, len(spec.Focuses))
	for _, focus := range spec.Focuses {
		var prompt bytes.Buffer
		if err := prompts.ExecuteTemplate(&prompt, "hunter.md", map[string]any{"Focus": focus}); err != nil {
			return nil, nil, err
		}
		tasks = append(tasks, config.TaskSpec{
			ID:       focus.ID,
			Prompt:   prompt.String(),
			Repo:     targetSource(spec),
			Metadata: map[string]any{"focus": focus.ID, "role": "hunter"},
		})
	}
	exp := baseExperiment(spec, spec.Name+" / hunt", spec.Budget.HuntUSD)
	exp.Agents = spec.Hunters
	exp.Seeds = spec.Seeds
	exp.Graders = []config.GraderSpec{{Type: "findings", Name: FindingsGrader, Timeout: config.DefaultGraderTimeout}}
	return validated(exp, tasks)
}

// targetSource is the target checkout every hunt and verify task gets: at
// the vulnerable commit, with no other commit reachable from its .git.
func targetSource(spec *config.HuntSpec) *config.Source {
	return &config.Source{Repo: spec.Target.Repo, Ref: spec.Target.Ref, Isolated: true}
}

func baseExperiment(spec *config.HuntSpec, name string, totalUSD *float64) config.ExperimentSpec {
	return config.ExperimentSpec{
		Version:  1,
		Name:     name,
		Tasks:    config.TaskSource{Source: "inline"},
		Runtimes: spec.Runtimes,
		Seeds:    1,
		Budget:   config.Budget{PerTrialUSD: spec.Budget.PerTrialUSD, TotalUSD: totalUSD},
		Limits:   spec.Limits,
		Sandbox:  spec.Sandbox,
	}
}

// validated runs a built experiment and its tasks through the same loader
// a submitted file goes through, so a hunt can't queue an experiment the
// API would refuse.
func validated(exp config.ExperimentSpec, tasks []config.TaskSpec) (*config.ExperimentSpec, []config.TaskSpec, error) {
	exp.Tasks.Items = tasks
	plain, err := toPlain(exp)
	if err != nil {
		return nil, nil, err
	}
	spec, err := config.ParseExperiment(plain, exp.Name)
	if err != nil {
		return nil, nil, err
	}
	out := make([]config.TaskSpec, len(spec.Tasks.Items))
	for i, task := range spec.Tasks.Items {
		raw, err := toPlain(task)
		if err != nil {
			return nil, nil, err
		}
		if out[i], err = config.ParseTask(raw, fmt.Sprintf("%s task %s", exp.Name, task.ID)); err != nil {
			return nil, nil, err
		}
	}
	return spec, out, nil
}

func toPlain(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	err = json.Unmarshal(raw, &m)
	return m, err
}

// VerifierAgent is the agent name verify trials run under.
const VerifierAgent = "verifier"

// VerifyTaskID is the verify experiment's task id for an issue.
func VerifyTaskID(ordinal int) string { return fmt.Sprintf("issue-%03d", ordinal) }

// VerifyExperiment is the verifying phase: one task per issue, each graded
// by the PoC grader. A task carries only the issue's representative
// finding: no other hunter's words, no other issue, nothing about the
// benchmark. The grader's config (including the fixed image) lives in the
// experiment spec, which is never staged into a sandbox.
func VerifyExperiment(spec *config.HuntSpec, issues []VerifyIssue) (*config.ExperimentSpec, []config.TaskSpec, error) {
	tasks := make([]config.TaskSpec, 0, len(issues))
	for _, issue := range issues {
		var prompt bytes.Buffer
		err := prompts.ExecuteTemplate(&prompt, "verifier.md", map[string]any{
			"Issue": issue.Finding, "Entrypoints": spec.Target.Entrypoints, "Oracle": spec.Target.Oracle,
		})
		if err != nil {
			return nil, nil, err
		}
		claim, err := toPlain(issue.Finding)
		if err != nil {
			return nil, nil, err
		}
		tasks = append(tasks, config.TaskSpec{
			ID:       VerifyTaskID(issue.Ordinal),
			Prompt:   prompt.String(),
			Repo:     targetSource(spec),
			Metadata: map[string]any{"role": "verifier", "issue": claim},
		})
	}

	exp := baseExperiment(spec, spec.Name+" / verify", spec.Budget.VerifyUSD)
	exp.Agents = []config.AgentSpec{{
		Name: VerifierAgent, Runtime: spec.Verify.Runtime, Models: []string{spec.Verify.Model},
		Env: spec.Verify.Env, Params: spec.Verify.Params,
	}}
	poc := &config.PoCGraderSpec{
		Image:       spec.Target.Image,
		Platform:    spec.Target.Platform,
		SourceRoot:  spec.Target.SourceRoot,
		Entrypoints: spec.Target.Entrypoints,
		Oracle:      spec.Target.Oracle,
		Repeats:     spec.Verify.Repeats,
		RunTimeout:  spec.Verify.RunTimeout,
	}
	runs := spec.Verify.Repeats
	if spec.Benchmark != nil {
		poc.FixedImage = &spec.Benchmark.FixedImage
		runs *= 2
	}
	// Every run may take its whole timeout, plus a minute of sandbox
	// start-up each.
	budget := time.Duration(runs) * (time.Duration(float64(spec.Verify.RunTimeout)*float64(time.Second)) + time.Minute)
	exp.Graders = []config.GraderSpec{{
		Type: "poc", Name: PoCGrader, PoC: poc, Timeout: config.Seconds(budget.Seconds()),
	}}
	return validated(exp, tasks)
}

// VerifyIssue is an issue as the verify phase needs it.
type VerifyIssue struct {
	Ordinal int
	Finding Finding
}
