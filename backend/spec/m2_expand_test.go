package spec

// Milestone 2: experiment expansion and fingerprints. BUILD_GUIDE step 2.

import (
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/experiments"
	"github.com/aadarshkt/agent-orch/backend/internal/spectest"
)

func seconds(s float64) *config.Seconds {
	v := config.Seconds(s)
	return &v
}

func taskList() []config.TaskSpec {
	return []config.TaskSpec{
		{ID: "b", Prompt: "second"},
		{ID: "a", Prompt: "first", Timeout: seconds(60)},
	}
}

func sortedTasks() []config.TaskSpec {
	tasks := taskList()
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
	return tasks
}

var saved = map[string]config.RuntimeSpec{
	"aider": {Name: "aider", Image: "aider:1", Env: map[string]string{"A": "runtime", "B": "runtime"}},
}

func expSpec(t *testing.T, overrides map[string]any) *config.ExperimentSpec {
	t.Helper()
	data := map[string]any{
		"name":  "exp",
		"tasks": map[string]any{"source": "inline", "items": []any{map[string]any{"id": "x", "prompt": "unused"}}},
		"agents": []any{
			map[string]any{"name": "one", "runtime": "aider", "models": []any{"m1", "m2"}, "env": map[string]any{"B": "agent"}},
			map[string]any{"name": "two", "runtime": "aider", "models": []any{"m3"}},
		},
		"seeds":  2,
		"limits": map[string]any{"timeout": "10m"},
	}
	maps.Copy(data, overrides)
	spec, err := config.ParseExperiment(data, "spec")
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func expand(t *testing.T, spec *config.ExperimentSpec, tasks []config.TaskSpec) []experiments.TrialPlan {
	t.Helper()
	plans, err := experiments.Expand(spec, tasks, saved)
	spectest.Must(t, err)
	return plans
}

func TestMatrixSizeAndOrder(t *testing.T) {
	plans := expand(t, expSpec(t, nil), sortedTasks())
	if len(plans) != 2*(2+1)*2 {
		t.Fatalf("%d plans", len(plans))
	}
	type cell struct {
		task, agent, model string
		seed               int
	}
	var got []cell
	for _, p := range plans[:6] {
		got = append(got, cell{p.TaskID, p.AgentName, p.Model, p.Seed})
	}
	want := []cell{
		{"a", "one", "m1", 0}, {"a", "one", "m1", 1},
		{"a", "one", "m2", 0}, {"a", "one", "m2", 1},
		{"a", "two", "m3", 0}, {"a", "two", "m3", 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order:\n got %v\nwant %v", got, want)
	}
}

func TestEnvAndTimeoutPrecedence(t *testing.T) {
	plans := expand(t, expSpec(t, nil), sortedTasks())
	first := plans[0]
	if !reflect.DeepEqual(first.Env, map[string]string{"A": "runtime", "B": "agent"}) {
		t.Fatalf("env = %v", first.Env)
	}
	if first.Timeout != 60 { // task "a" sets its own
		t.Fatalf("timeout = %v", first.Timeout)
	}
	if last := plans[len(plans)-1]; last.Timeout != 600 { // task "b" falls back to limits
		t.Fatalf("timeout = %v", last.Timeout)
	}
}

func TestInlineRuntimeOverridesSaved(t *testing.T) {
	spec := expSpec(t, map[string]any{"runtimes": []any{map[string]any{"name": "aider", "image": "aider:2"}}})
	for _, p := range expand(t, spec, taskList()) {
		if p.Runtime.Image != "aider:2" {
			t.Fatalf("image = %q", p.Runtime.Image)
		}
	}
}

func TestUnknownRuntimeNamesAgentAndRuntime(t *testing.T) {
	spec := expSpec(t, map[string]any{"agents": []any{
		map[string]any{"name": "ghost-agent", "runtime": "nope", "models": []any{"m"}},
	}})
	_, err := experiments.Expand(spec, taskList(), saved)
	spectest.SkipIfNotBuilt(t, err)
	if err == nil || !strings.Contains(err.Error(), "ghost-agent") || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v, want one naming ghost-agent and nope", err)
	}
}

func TestRefusesAbsurdExperiments(t *testing.T) {
	var models []any
	for i := range 50 {
		models = append(models, fmt.Sprintf("m%d", i))
	}
	spec := expSpec(t, map[string]any{
		"seeds":  100,
		"agents": []any{map[string]any{"name": "a", "runtime": "aider", "models": models}},
	})
	var many []config.TaskSpec
	for i := range 25 { // 25 * 50 * 100 = 125k
		many = append(many, config.TaskSpec{ID: fmt.Sprintf("t%d", i), Prompt: "p"})
	}
	_, err := experiments.Expand(spec, many, saved)
	spectest.SkipIfNotBuilt(t, err)
	if err == nil || !(strings.Contains(err.Error(), "125000") || strings.Contains(err.Error(), "125,000")) {
		t.Fatalf("err = %v, want a refusal that says 125000", err)
	}
}

func TestFingerprintIsStableAndSensitive(t *testing.T) {
	defer spectest.Guard(t)
	plans := expand(t, expSpec(t, nil), sortedTasks())
	taskA := sortedTasks()[0]
	base := plans[0]
	fp := experiments.Fingerprint(base, taskA)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(fp) {
		t.Fatalf("fingerprint %q is not hex sha256", fp)
	}
	same := base
	same.Env = maps.Clone(base.Env)
	if experiments.Fingerprint(same, taskA) != fp {
		t.Fatal("an equal plan must give the same fingerprint")
	}
	renamed := base
	renamed.AgentName = "renamed"
	if experiments.Fingerprint(renamed, taskA) != fp {
		t.Fatal("display names don't change behaviour")
	}

	digest := "sha256:abc"
	changes := map[string]func(p *experiments.TrialPlan){
		"model":  func(p *experiments.TrialPlan) { p.Model = "other" },
		"seed":   func(p *experiments.TrialPlan) { p.Seed = 99 },
		"digest": func(p *experiments.TrialPlan) { p.ImageDigest = &digest },
		"env": func(p *experiments.TrialPlan) {
			p.Env = maps.Clone(base.Env)
			p.Env["X"] = "1"
		},
	}
	for name, change := range changes {
		changed := base
		change(&changed)
		if experiments.Fingerprint(changed, taskA) == fp {
			t.Errorf("changing %s must change the fingerprint", name)
		}
	}
	otherTask := taskA
	otherTask.Prompt = "different"
	if experiments.Fingerprint(base, otherTask) == fp {
		t.Error("changing the prompt must change the fingerprint")
	}
}
