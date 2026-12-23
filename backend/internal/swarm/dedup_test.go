package swarm

import (
	"reflect"
	"testing"
)

func ln(n int) *int { return &n }

func members(groups []Group) [][]int {
	out := make([][]int, len(groups))
	for i, g := range groups {
		out[i] = g.Members
	}
	return out
}

func TestDedupMergesNearbyFindingsOfOneClass(t *testing.T) {
	items := []DedupItem{
		{File: "a.py", CWE: "CWE-22", LineStart: ln(10), LineEnd: ln(14)},
		{File: "a.py", CWE: "CWE-23", LineStart: ln(20), LineEnd: ln(22)},   // same family, within slack
		{File: "a.py", CWE: "CWE-22", LineStart: ln(200), LineEnd: ln(201)}, // far away
		{File: "a.py", CWE: "CWE-78", LineStart: ln(11)},                    // other class
		{File: "b.py", CWE: "CWE-22", LineStart: ln(10)},                    // other file
	}
	got := members(Dedup(items))
	want := [][]int{{3}, {0, 1}, {2}, {4}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("groups = %v, want %v", got, want)
	}
}

func TestDedupGroupsByScopeWithoutACWE(t *testing.T) {
	items := []DedupItem{
		{File: "a.py", Scope: "authz", LineStart: ln(5)},
		{File: "a.py", Scope: "authz", LineStart: ln(9)},
		{File: "a.py", Scope: "redos", LineStart: ln(9)},
	}
	if got := len(Dedup(items)); got != 2 {
		t.Fatalf("%d groups, want 2", got)
	}
}

func TestFindingsWithoutLinesJoinTheLargestGroup(t *testing.T) {
	items := []DedupItem{
		{File: "a.py", CWE: "CWE-22", LineStart: ln(10)},
		{File: "a.py", CWE: "CWE-22", LineStart: ln(100)},
		{File: "a.py", CWE: "CWE-22", LineStart: ln(105)},
		{File: "a.py", CWE: "CWE-22"},
		{File: "c.py", CWE: "CWE-22"},
	}
	got := members(Dedup(items))
	want := [][]int{{0}, {1, 2, 3}, {4}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("groups = %v, want %v", got, want)
	}
}

func TestTheCanonicalFindingIsTheMostDetailed(t *testing.T) {
	items := []DedupItem{
		{File: "a.py", CWE: "CWE-22", LineStart: ln(10), Detail: 5},
		{File: "a.py", CWE: "CWE-22", LineStart: ln(12), Detail: 50},
		{File: "a.py", CWE: "CWE-22", LineStart: ln(14), Detail: 50},
	}
	g := Dedup(items)
	if len(g) != 1 || g[0].Canonical != 1 || *g[0].LineStart != 10 || *g[0].LineEnd != 14 {
		t.Fatalf("group = %+v", g)
	}
}

func TestDedupIsDeterministic(t *testing.T) {
	items := []DedupItem{
		{File: "z.py", CWE: "CWE-89", LineStart: ln(3)},
		{File: "a.py", CWE: "CWE-89", LineStart: ln(3)},
		{File: "m.py", CWE: "CWE-89"},
	}
	first := members(Dedup(items))
	for range 10 {
		if got := members(Dedup(items)); !reflect.DeepEqual(got, first) {
			t.Fatalf("%v != %v", got, first)
		}
	}
}
