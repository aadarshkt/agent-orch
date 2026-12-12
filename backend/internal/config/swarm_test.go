package config

import (
	"strings"
	"testing"
)

func minimalSwarm() map[string]any {
	return map[string]any{
		"kind":    "swarm",
		"name":    "s",
		"target":  map[string]any{"repo": "r", "commit": "c"},
		"runtime": map[string]any{"name": "rt", "image": "img"},
		"model":   "m",
	}
}

func TestSwarmDefaults(t *testing.T) {
	spec, err := ParseSwarm(minimalSwarm(), "s")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Version != 1 || spec.Replicas != 1 || len(spec.Scopes) != len(BuiltinScopes) ||
		spec.Sandbox.Network != "gateway-only" || spec.Limits.Timeout != 1800 || spec.Limits.MaxAttempts != 3 {
		t.Fatalf("spec = %+v", spec)
	}
	for _, sc := range spec.Scopes {
		if sc.Focus == "" {
			t.Fatalf("scope %s has no focus", sc.ID)
		}
	}
}

func TestSwarmScopesMayBeStringsOrObjects(t *testing.T) {
	data := minimalSwarm()
	data["scopes"] = []any{"ssrf", map[string]any{"id": "parser", "focus": "the tokenizer"}}
	spec, err := ParseSwarm(data, "s")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Scopes[0].Focus != BuiltinFocus("ssrf") || spec.Scopes[1].Focus != "the tokenizer" {
		t.Fatalf("scopes = %+v", spec.Scopes)
	}
}

func TestSwarmValidationNamesEveryProblem(t *testing.T) {
	data := map[string]any{
		"kind":     "swarm",
		"target":   map[string]any{"repo": "r", "commit": "c", "fixed_commit": "c"},
		"runtime":  map[string]any{"name": "rt"},
		"scopes":   []any{"unknown-scope", "ssrf", "ssrf", "Bad Id"},
		"replicas": 0,
		"sandbox":  map[string]any{"network": "allowlist"},
		"budjet":   map[string]any{},
	}
	_, err := ParseSwarm(data, "s")
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{"budjet: unknown field"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
	delete(data, "budjet")
	_, err = ParseSwarm(data, "s")
	for _, want := range []string{"name: field required", "fixed_commit: must differ", "runtime.image: field required",
		"model: field required", "needs a focus", "duplicate scope", "scope id must be", "replicas: must be between",
		"sandbox.network"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestSwarmRefusesTooManyTrials(t *testing.T) {
	data := minimalSwarm()
	data["replicas"] = 50
	scopes := []any{}
	for i := range 11 {
		scopes = append(scopes, map[string]any{"id": "s" + string(rune('a'+i)), "focus": "f"})
	}
	data["scopes"] = scopes
	if _, err := ParseSwarm(data, "s"); err == nil || !strings.Contains(err.Error(), "discovery trials") {
		t.Fatalf("err = %v", err)
	}
}

func TestTaskFilesMustStayRelative(t *testing.T) {
	for _, bad := range []string{"/etc/x", "../x", "a/../../x", "a//b", ""} {
		_, err := ParseTask(map[string]any{"id": "t", "prompt": "p", "files": map[string]any{bad: "x"}}, "t")
		if err == nil {
			t.Errorf("file %q: want an error", bad)
		}
	}
	if _, err := ParseTask(map[string]any{"id": "t", "prompt": "p", "files": map[string]any{"poc/run.sh": "x"}}, "t"); err != nil {
		t.Fatal(err)
	}
}
