package swarm

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
)

func testSpec(t *testing.T, extra map[string]any) *config.SwarmSpec {
	t.Helper()
	data := map[string]any{
		"kind":     "swarm",
		"name":     "toy",
		"target":   map[string]any{"repo": "https://example.com/toy.git", "commit": "v1", "fixed_commit": "v2"},
		"runtime":  map[string]any{"name": "agent", "image": "img:1", "command": []any{"/agent/run.sh"}},
		"model":    "m",
		"scopes":   []any{"path-traversal", map[string]any{"id": "custom", "focus": "the parser"}},
		"replicas": 3,
		"budget":   map[string]any{"per_trial_usd": 2},
		"limits":   map[string]any{"timeout": "30m"},
	}
	for k, v := range extra {
		data[k] = v
	}
	spec, err := config.ParseSwarm(data, "test")
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestDiscoverIsOneTaskPerScopeRunReplicasTimes(t *testing.T) {
	spec := testSpec(t, map[string]any{"instructions": "look at lib/"})
	exp, tasks, err := DiscoverExperiment(spec)
	if err != nil {
		t.Fatal(err)
	}
	if exp.Name != "toy/discover" || exp.Seeds != 3 || len(tasks) != 2 || *exp.Budget.PerTrialUSD != 2 {
		t.Fatalf("exp %s seeds %d tasks %d", exp.Name, exp.Seeds, len(tasks))
	}
	pt := tasks[0]
	if pt.ID != "path-traversal" || pt.Repo.Ref != "v1" || !strings.Contains(pt.Prompt, "Path traversal and arbitrary file") ||
		!strings.Contains(pt.Prompt, "look at lib/") || !strings.Contains(pt.Prompt, "/workspace/out/findings.json") {
		t.Fatalf("task = %+v", pt)
	}
	if !strings.Contains(pt.Prompt, "You have 30 minutes") {
		t.Fatalf("no time limit in the prompt: %s", pt.Prompt)
	}
	if !strings.Contains(tasks[1].Prompt, "the parser") {
		t.Fatalf("custom scope focus missing: %s", tasks[1].Prompt)
	}
	if exp.Agents[0].Env[SwarmPhaseEnv] != PhaseDiscover || exp.Sandbox.Network != "gateway-only" {
		t.Fatalf("agent env %v, network %s", exp.Agents[0].Env, exp.Sandbox.Network)
	}
}

func TestVerifyIsOneTaskPerGroupWithAPoCGrader(t *testing.T) {
	spec := testSpec(t, map[string]any{"verify": map[string]any{"model": "m2", "per_trial_usd": 0.5, "timeout": "10m"}})
	g := uuid.New()
	exp, tasks, err := VerifyExperiment(spec, []VerifyItem{{GroupID: g, Reports: 4, Finding: Finding{Title: "Traversal", File: "a.py"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != "g-"+g.String() || !strings.Contains(tasks[0].Prompt, `"title": "Traversal"`) ||
		!strings.Contains(tasks[0].Prompt, "4 independent agents") || !strings.Contains(tasks[0].Prompt, "You have 10 minutes") {
		t.Fatalf("tasks = %+v", tasks)
	}
	if exp.Agents[0].Models[0] != "m2" || *exp.Budget.PerTrialUSD != 0.5 || exp.Limits.Timeout != 600 || exp.Seeds != 1 {
		t.Fatalf("exp = %+v", exp)
	}
	if len(exp.Graders) != 1 || exp.Graders[0].Name != GraderPoCRuns {
		t.Fatalf("graders = %+v", exp.Graders)
	}
}

func TestReplayRunsEachPoCAtBothCommitsWithoutAModel(t *testing.T) {
	spec := testSpec(t, nil)
	g := uuid.New()
	exp, tasks, err := ReplayExperiment(spec, []ReplayItem{{GroupID: g, PoC: map[string]string{"run.sh": "exit 0", "lib/x.py": "pass"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 || tasks[0].Repo.Ref != "v1" || tasks[1].Repo.Ref != "v2" {
		t.Fatalf("tasks = %+v", tasks)
	}
	if tasks[0].Files["poc/run.sh"] != "exit 0" || tasks[0].Files["poc/lib/x.py"] != "pass" || len(tasks[0].Check) == 0 {
		t.Fatalf("files %v check %v", tasks[0].Files, tasks[0].Check)
	}
	rt := exp.Runtimes[0]
	if rt.Image != "img:1" || rt.Command[0] != "true" || exp.Agents[0].Runtime != rt.Name || exp.Sandbox.Network != "none" {
		t.Fatalf("runtime %+v agent %+v network %s", rt, exp.Agents[0], exp.Sandbox.Network)
	}
	if exp.Budget.PerTrialUSD != nil {
		t.Fatal("a replay never calls a model, so it has no budget")
	}

	spec.Target.FixedCommit = ""
	_, tasks, _ = ReplayExperiment(spec, []ReplayItem{{GroupID: g, PoC: map[string]string{"run.sh": "x"}}})
	if len(tasks) != 1 {
		t.Fatalf("without a fixed commit: %d tasks, want 1", len(tasks))
	}
}
