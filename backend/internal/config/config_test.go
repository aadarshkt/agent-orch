package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func minimal(overrides map[string]any) map[string]any {
	data := map[string]any{
		"name":   "exp",
		"tasks":  map[string]any{"source": "inline", "items": []any{map[string]any{"id": "t1", "prompt": "do it"}}},
		"agents": []any{map[string]any{"name": "a", "runtime": "r", "models": []any{"m1"}}},
	}
	for k, v := range overrides {
		data[k] = v
	}
	return data
}

func mustFail(t *testing.T, err error, contains ...string) {
	t.Helper()
	var cfgErr *Error
	if !errors.As(err, &cfgErr) {
		t.Fatalf("want a config.Error, got %v", err)
	}
	for _, s := range contains {
		if !strings.Contains(err.Error(), s) {
			t.Fatalf("error %q does not mention %q", err, s)
		}
	}
}

func TestDurationUnits(t *testing.T) {
	cases := map[any]float64{90: 90, "45s": 45, "30m": 1800, "2h": 7200, "1500ms": 1.5}
	for in, want := range cases {
		got, err := ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("ParseDuration(%v) = %v, %v; want %v", in, got, err, want)
		}
	}
}

func TestDurationRejectsGarbageAndNonPositive(t *testing.T) {
	for _, bad := range []any{"soon", "10d", "-5", "0", true} {
		if _, err := ParseDuration(bad); err == nil {
			t.Errorf("ParseDuration(%v) should fail", bad)
		}
	}
}

func TestExampleValidates(t *testing.T) {
	path := filepath.Join("..", "..", "examples", "hello", "experiment.yaml")
	spec, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := LoadTasks(spec, filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if ids := []string{tasks[0].ID, tasks[1].ID}; !reflect.DeepEqual(ids, []string{"greet", "greet-fail"}) || len(tasks) != 2 {
		t.Fatalf("task ids = %v", ids)
	}
	if !strings.HasPrefix(tasks[0].Prompt, "Write a greeting") {
		t.Fatalf("prompt not loaded from prompt.md: %q", tasks[0].Prompt)
	}
	if spec.Limits.Timeout != 120 {
		t.Fatalf("timeout = %v", spec.Limits.Timeout)
	}
}

func TestDefaults(t *testing.T) {
	spec, err := ParseExperiment(minimal(map[string]any{
		"graders": []any{map[string]any{"type": "command", "name": "g"}},
		"limits":  map[string]any{"max_concurrency": 5},
	}), "exp")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Version != 1 || spec.Seeds != 1 || spec.Sandbox.Network != "gateway-only" {
		t.Fatalf("top-level defaults: %+v", spec)
	}
	if spec.Limits.Timeout != 1800 || spec.Limits.MaxAttempts != 3 || *spec.Limits.MaxConcurrency != 5 {
		t.Fatalf("limits defaults: %+v", spec.Limits)
	}
	if spec.Graders[0].Timeout != DefaultGraderTimeout {
		t.Fatalf("grader timeout = %v", spec.Graders[0].Timeout)
	}
	// Empty lists encode as [], not null.
	raw, _ := json.Marshal(spec)
	if !strings.Contains(string(raw), `"runtimes":[]`) {
		t.Fatalf("nil list in %s", raw)
	}
}

func TestUnknownKeysAreErrors(t *testing.T) {
	_, err := ParseExperiment(minimal(map[string]any{"budjet": map[string]any{"total_usd": 5}}), "exp")
	mustFail(t, err, "budjet")
	_, err = ParseExperiment(minimal(map[string]any{"limits": map[string]any{"timout": "5m"}}), "exp")
	mustFail(t, err, "limits.timout")
}

func TestBadDurationIsLocated(t *testing.T) {
	_, err := ParseExperiment(minimal(map[string]any{"limits": map[string]any{"timeout": "soon"}}), "exp")
	mustFail(t, err, "limits.timeout", "not a duration")
}

func TestModelShorthand(t *testing.T) {
	spec, err := ParseExperiment(minimal(map[string]any{
		"agents": []any{map[string]any{"name": "a", "runtime": "r", "model": "m1"}},
	}), "exp")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(spec.Agents[0].Models, []string{"m1"}) || spec.Agents[0].Model != nil {
		t.Fatalf("agent = %+v", spec.Agents[0])
	}
}

func TestDuplicateAgentNames(t *testing.T) {
	agent := map[string]any{"name": "a", "runtime": "r", "models": []any{"m"}}
	_, err := ParseExperiment(minimal(map[string]any{"agents": []any{agent, agent}}), "exp")
	mustFail(t, err, "duplicate agent names: a")
}

func TestAgentNeedsAModel(t *testing.T) {
	_, err := ParseExperiment(minimal(map[string]any{
		"agents": []any{map[string]any{"name": "a", "runtime": "r", "models": []any{}}},
	}), "exp")
	mustFail(t, err, "agents.0.models")
}

func TestTaskSourceNeedsLocation(t *testing.T) {
	_, err := ParseExperiment(minimal(map[string]any{"tasks": map[string]any{"source": "dir"}}), "exp")
	mustFail(t, err, "needs `path`")
	_, err = ParseExperiment(minimal(map[string]any{"tasks": map[string]any{"source": "inline"}}), "exp")
	mustFail(t, err, "needs `items`")
}

func TestTaskIDsArePathSafe(t *testing.T) {
	for _, bad := range []string{"../x", "a/b", "", "-lead"} {
		_, err := ParseExperiment(minimal(map[string]any{
			"tasks": map[string]any{"source": "inline", "items": []any{map[string]any{"id": bad, "prompt": "p"}}},
		}), "exp")
		mustFail(t, err, "tasks.items.0.id")
	}
}

func TestWrongTypeIsLocated(t *testing.T) {
	_, err := ParseExperiment(minimal(map[string]any{"seeds": "three"}), "exp")
	mustFail(t, err, "seeds")
}

// ── task loading ─────────────────────────────────────────────────────────

func writeJSONL(t *testing.T, dir string, rows []map[string]any) string {
	t.Helper()
	var lines []string
	for _, row := range rows {
		raw, _ := json.Marshal(row)
		lines = append(lines, string(raw))
	}
	path := filepath.Join(dir, "tasks.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func ids(tasks []TaskSpec) []string {
	out := make([]string, len(tasks))
	for i, t := range tasks {
		out[i] = t.ID
	}
	return out
}

func TestJSONLSortedFilteredLimited(t *testing.T) {
	dir := t.TempDir()
	var rows []map[string]any
	for _, id := range []string{"t3", "t1", "t2", "t10"} {
		rows = append(rows, map[string]any{"id": id, "prompt": "p"})
	}
	writeJSONL(t, dir, rows)
	spec, err := ParseExperiment(minimal(map[string]any{"tasks": map[string]any{
		"source": "jsonl", "path": "tasks.jsonl", "include": []any{"t1*", "t2"}, "limit": 2,
	}}), "exp")
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := LoadTasks(spec, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(tasks); !reflect.DeepEqual(got, []string{"t1", "t10"}) {
		t.Fatalf("ids = %v", got)
	}
}

func TestJSONLReportsLineNumbers(t *testing.T) {
	dir := t.TempDir()
	path := writeJSONL(t, dir, []map[string]any{{"id": "ok", "prompt": "p"}, {"id": "bad"}})
	spec, _ := ParseExperiment(minimal(map[string]any{"tasks": map[string]any{"source": "jsonl", "path": "tasks.jsonl"}}), "exp")
	_, err := LoadTasks(spec, dir)
	mustFail(t, err, path+":2")
}

func TestDuplicateTaskIDs(t *testing.T) {
	dir := t.TempDir()
	writeJSONL(t, dir, []map[string]any{{"id": "a", "prompt": "p"}, {"id": "a", "prompt": "q"}})
	spec, _ := ParseExperiment(minimal(map[string]any{"tasks": map[string]any{"source": "jsonl", "path": "tasks.jsonl"}}), "exp")
	_, err := LoadTasks(spec, dir)
	mustFail(t, err, "duplicate task ids: a")
}

func TestDirUsesFolderNameAsID(t *testing.T) {
	dir := t.TempDir()
	taskDir := filepath.Join(dir, "tasks", "fix-bug")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yamlText := "prompt: inline prompt wins\ntimeout: 5m\n"
	if err := os.WriteFile(filepath.Join(taskDir, "task.yaml"), []byte(yamlText), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, _ := ParseExperiment(minimal(map[string]any{"tasks": map[string]any{"source": "dir", "path": "tasks"}}), "exp")
	tasks, err := LoadTasks(spec, dir)
	if err != nil {
		t.Fatal(err)
	}
	task := tasks[0]
	if task.ID != "fix-bug" || task.Prompt != "inline prompt wins" || task.Timeout == nil || *task.Timeout != 300 {
		t.Fatalf("task = %+v", task)
	}
}

func TestEmptyMatchIsAnError(t *testing.T) {
	dir := t.TempDir()
	writeJSONL(t, dir, []map[string]any{{"id": "a", "prompt": "p"}})
	spec, _ := ParseExperiment(minimal(map[string]any{"tasks": map[string]any{
		"source": "jsonl", "path": "tasks.jsonl", "include": []any{"zzz"},
	}}), "exp")
	_, err := LoadTasks(spec, dir)
	mustFail(t, err, "matched no tasks")
}
