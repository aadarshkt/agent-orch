package hunt

import (
	"testing"

	"github.com/google/uuid"
)

func sf(trial int, file, family, function string, start, end int) StoredFinding {
	return StoredFinding{
		ID:      uuid.New(),
		TrialID: uuid.UUID{byte(trial)},
		Finding: Finding{Title: file, Family: family, Location: Location{File: file, StartLine: start, EndLine: end, Function: function}},
	}
}

func TestDedupChainsOverlaps(t *testing.T) {
	// 10-12 ~ 20-22 ~ 30-32 (each 8 apart, within 2*5), but 10-12 and 30-32
	// alone are 18 apart: the chain still makes one issue.
	clusters := Dedup([]StoredFinding{
		sf(1, "a.c", FamilyMemory, "", 10, 12),
		sf(2, "a.c", FamilyMemory, "", 20, 22),
		sf(3, "a.c", FamilyMemory, "", 30, 32),
	}, DefaultWindow)
	if len(clusters) != 1 || clusters[0].StartLine != 10 || clusters[0].EndLine != 32 || clusters[0].HunterCount != 3 {
		t.Fatalf("clusters: %+v", clusters)
	}
}

func TestDedupSameFunctionDistantLines(t *testing.T) {
	clusters := Dedup([]StoredFinding{
		sf(1, "a.c", FamilyMemory, "parse", 10, 12),
		sf(2, "a.c", FamilyMemory, "parse", 300, 302),
	}, DefaultWindow)
	if len(clusters) != 1 {
		t.Fatalf("same function should merge: %+v", clusters)
	}
}

func TestDedupKeepsApart(t *testing.T) {
	cases := map[string][]StoredFinding{
		"different families": {sf(1, "a.c", FamilyMemory, "f", 10, 12), sf(2, "a.c", FamilyInjection, "f", 10, 12)},
		"different files":    {sf(1, "a.c", FamilyMemory, "f", 10, 12), sf(2, "b.c", FamilyMemory, "f", 10, 12)},
		"distant lines":      {sf(1, "a.c", FamilyMemory, "f", 10, 12), sf(2, "a.c", FamilyMemory, "g", 40, 42)},
	}
	for name, findings := range cases {
		if clusters := Dedup(findings, DefaultWindow); len(clusters) != 2 {
			t.Errorf("%s: want 2 issues, got %d", name, len(clusters))
		}
	}
}

func TestDedupRankAndRepresentative(t *testing.T) {
	conf := 0.9
	detailed := sf(2, "a.c", FamilyMemory, "f", 10, 12)
	detailed.Finding.Path = []string{"a", "b", "c"}
	detailed.Finding.Confidence = &conf
	detailed.Finding.Severity = "medium"
	lone := sf(3, "z.c", FamilyMemory, "g", 1, 2)
	lone.Finding.Severity = "critical"
	clusters := Dedup([]StoredFinding{
		lone,
		sf(1, "a.c", FamilyMemory, "f", 10, 12),
		detailed,
		sf(1, "a.c", FamilyMemory, "f", 11, 11), // same trial again: one hunter
	}, DefaultWindow)
	if len(clusters) != 2 {
		t.Fatalf("want 2, got %+v", clusters)
	}
	top := clusters[0]
	// Two independent hunters beat one hunter's critical claim.
	if top.File != "a.c" || top.HunterCount != 2 || top.FindingCount != 3 || top.Severity != "medium" {
		t.Fatalf("top: %+v", top)
	}
	if top.Representative != 2 {
		t.Fatalf("the detailed finding should represent the issue, got %d", top.Representative)
	}
}

// The fake hunter's output, from both models, dedups into the real bug and
// the decoy.
func TestDedupFakeHunterOutput(t *testing.T) {
	var all []StoredFinding
	trial := 0
	for model := 0; model < 2; model++ {
		for _, g := range fakeHunterGrades(t) {
			trial++
			for _, f := range g.details.(map[string]any)["findings"].([]Finding) {
				all = append(all, StoredFinding{ID: uuid.New(), TrialID: uuid.UUID{byte(trial)}, Finding: f})
			}
		}
	}
	clusters := Dedup(all, DefaultWindow)
	if len(clusters) != 2 {
		t.Fatalf("want 2 issues, got %d: %+v", len(clusters), clusters)
	}
	if clusters[0].File != "src/record.c" || clusters[0].FindingCount != 6 || clusters[0].HunterCount != 6 ||
		clusters[1].File != "src/name.c" || clusters[1].FindingCount != 4 {
		t.Fatalf("clusters: %+v", clusters)
	}
}
