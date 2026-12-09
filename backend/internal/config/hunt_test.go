package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestToyHuntLoads(t *testing.T) {
	if _, err := os.Stat("../../examples/hunts/toy/toy.git"); err != nil {
		t.Skip("run examples/hunts/toy/build.sh first")
	}
	spec, err := LoadHunt("../../examples/hunts/toy/hunt.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(spec.Target.Repo) {
		t.Errorf("target.repo %q should resolve to an absolute path", spec.Target.Repo)
	}
	if spec.HuntTrials() != 6 || spec.Verify.Repeats != 3 || spec.MaxVerified() != 10 {
		t.Errorf("trials %d, repeats %d, max verified %d", spec.HuntTrials(), spec.Verify.Repeats, spec.MaxVerified())
	}
}

// minimalHunt is a valid hunt as decoded YAML; each case breaks one thing.
func minimalHunt() map[string]any {
	return map[string]any{
		"version": 1,
		"name":    "h",
		"target": map[string]any{
			"repo": "https://example.com/r.git", "ref": strings.Repeat("a", 40), "image": "t:vuln",
			"source_root": "/src", "oracle": "sanitizer",
			"entrypoints": map[string]any{"run": []any{"/bin/t", "{input}"}},
		},
		"benchmark": map[string]any{
			"id": "b", "fixed_ref": strings.Repeat("b", 40), "fixed_image": "t:fixed",
			"locations": []any{map[string]any{"file": "a.c"}},
		},
		"focuses":  []any{map[string]any{"id": "f1", "prompt": "p"}},
		"runtimes": []any{map[string]any{"name": "rt", "image": "agent:1"}},
		"hunters":  []any{map[string]any{"name": "h", "runtime": "rt", "model": "m"}},
		"verify":   map[string]any{"runtime": "rt", "model": "m"},
	}
}

func TestMinimalHuntIsValid(t *testing.T) {
	spec, err := ParseHunt(minimalHunt(), "hunt")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Hunters[0].Models[0] != "m" || spec.Verify.Repeats != 3 || spec.Seeds != 1 || spec.Sandbox.Network != "gateway-only" {
		t.Fatalf("defaults not applied: %+v", spec)
	}
}

func TestHuntValidation(t *testing.T) {
	set := func(path string, value any) func(map[string]any) {
		return func(m map[string]any) {
			parts := strings.Split(path, ".")
			cur := m
			for _, p := range parts[:len(parts)-1] {
				cur = cur[p].(map[string]any)
			}
			cur[parts[len(parts)-1]] = value
		}
	}
	cases := map[string]struct {
		change func(map[string]any)
		want   string
	}{
		"branch ref":            {set("target.ref", "main"), "target.ref"},
		"relative repo":         {set("target.repo", "./toy.git"), "relative path"},
		"no input placeholder":  {set("target.entrypoints", map[string]any{"run": []any{"/bin/t"}}), "{input}"},
		"bad entrypoint name":   {set("target.entrypoints", map[string]any{"Run Me": []any{"/bin/t", "{input}"}}), "entrypoint names"},
		"canary not built":      {set("target.oracle", "canary"), "not built yet"},
		"sanitizer needs root":  {set("target.source_root", ""), "source_root"},
		"fixed image is target": {set("benchmark.fixed_image", "t:vuln"), "must differ from target.image"},
		"fixed ref is target":   {set("benchmark.fixed_ref", strings.Repeat("a", 40)), "must differ from target.ref"},
		"agent in fixed image":  {set("runtimes", []any{map[string]any{"name": "rt", "image": "t:fixed"}}), "never run in it"},
		"no focuses":            {set("focuses", []any{}), "at least one focus"},
		"dup focuses": {set("focuses", []any{map[string]any{"id": "f", "prompt": "p"}, map[string]any{"id": "f", "prompt": "q"}}),
			"duplicate focus names"},
		"no verify runtime": {set("verify.runtime", ""), "verify.runtime"},
		"too many repeats":  {set("verify.repeats", 11), "verify.repeats"},
		"unknown field":     {set("target.oracel", "x"), "unknown field"},
		"over hunt budget": {func(m map[string]any) {
			m["budget"] = map[string]any{"per_trial_usd": 1, "hunt_usd": 0.5}
		}, "over the cap"},
		"cap without per trial": {set("budget", map[string]any{"hunt_usd": 5}), "budget.per_trial_usd"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			m := minimalHunt()
			tc.change(m)
			_, err := ParseHunt(m, "hunt")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error containing %q, got %v", tc.want, err)
			}
		})
	}
}
