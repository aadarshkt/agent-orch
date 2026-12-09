package hunt

// Dedup: twenty hunters report the same bug many times, in different words.
// Verifying every copy wastes money, and counting every copy makes the
// report lie. Findings are grouped by (file, bug family), and within a
// group two findings are the same issue when they name the same function or
// their line ranges overlap once each is widened by a few lines. Union-find
// makes it transitive: A~B and B~C put all three together.
//
// Merging two different bugs is worse than leaving a duplicate (the second
// bug disappears behind the first's verdict), so the rule is deliberately
// narrow; a second, model-based pass can merge what it leaves apart.

import (
	"cmp"
	"slices"

	"github.com/google/uuid"
)

// DefaultWindow is how many lines each side of a finding's range is widened
// by before ranges are compared.
const DefaultWindow = 5

// StoredFinding is a finding as ingested: which trial reported it.
type StoredFinding struct {
	ID      uuid.UUID
	TrialID uuid.UUID
	Finding Finding
}

// Cluster is one issue: the findings that describe it, and its rank.
type Cluster struct {
	Members        []int // indices into the input
	Representative int   // index into the input
	Family         string
	File           string
	StartLine      int // the span of every member
	EndLine        int
	Function       string // the representative's
	Severity       string // the highest any member claimed
	FindingCount   int
	HunterCount    int // distinct trials
}

// Dedup clusters findings and returns the clusters in verification order:
// most independent hunters first, then severity, then family, then
// location (so equal inputs always rank the same way).
func Dedup(findings []StoredFinding, window int) []Cluster {
	uf := newUnionFind(len(findings))
	groups := map[[2]string][]int{}
	for i, sf := range findings {
		key := [2]string{sf.Finding.Location.File, sf.Finding.Family}
		groups[key] = append(groups[key], i)
	}
	for _, members := range groups {
		for a := 0; a < len(members); a++ {
			for b := a + 1; b < len(members); b++ {
				if sameIssue(findings[members[a]].Finding.Location, findings[members[b]].Finding.Location, window) {
					uf.union(members[a], members[b])
				}
			}
		}
	}

	byRoot := map[int][]int{}
	for i := range findings {
		root := uf.find(i)
		byRoot[root] = append(byRoot[root], i)
	}
	clusters := make([]Cluster, 0, len(byRoot))
	for _, members := range byRoot {
		clusters = append(clusters, buildCluster(findings, members))
	}
	slices.SortFunc(clusters, func(a, b Cluster) int {
		return cmp.Or(
			cmp.Compare(b.HunterCount, a.HunterCount),
			cmp.Compare(severityRank[b.Severity], severityRank[a.Severity]),
			cmp.Compare(familyWeight[b.Family], familyWeight[a.Family]),
			cmp.Compare(a.File, b.File),
			cmp.Compare(a.StartLine, b.StartLine),
			cmp.Compare(a.Family, b.Family),
		)
	})
	return clusters
}

// sameIssue: same named function, or ranges within 2*window lines of each
// other (each widened by window).
func sameIssue(a, b Location, window int) bool {
	if a.Function != "" && a.Function == b.Function {
		return true
	}
	return a.StartLine <= b.EndLine+2*window && b.StartLine <= a.EndLine+2*window
}

func buildCluster(findings []StoredFinding, members []int) Cluster {
	slices.Sort(members)
	c := Cluster{Members: members, Representative: members[0], FindingCount: len(members)}
	trials := map[uuid.UUID]bool{}
	for _, i := range members {
		f := findings[i].Finding
		trials[findings[i].TrialID] = true
		if c.StartLine == 0 || f.Location.StartLine < c.StartLine {
			c.StartLine = f.Location.StartLine
		}
		if f.Location.EndLine > c.EndLine {
			c.EndLine = f.Location.EndLine
		}
		if severityRank[f.Severity] > severityRank[c.Severity] {
			c.Severity = f.Severity
		}
		if completeness(f) > completeness(findings[c.Representative].Finding) {
			c.Representative = i
		}
	}
	rep := findings[c.Representative].Finding
	c.Family, c.File, c.Function = rep.Family, rep.Location.File, rep.Location.Function
	c.HunterCount = len(trials)
	return c
}

// completeness ranks findings for representative: the clearest path from
// source to sink wins, confidence breaks ties. The verifier only sees the
// representative, so it should be the most explicit claim.
func completeness(f Finding) float64 {
	score := float64(min(len(f.Path), 10)) * 10
	for _, present := range []bool{f.Location.Function != "", f.Preconditions != "", f.Evidence != ""} {
		if present {
			score += 5
		}
	}
	if f.Confidence != nil {
		score += *f.Confidence
	}
	return score
}

var severityRank = map[string]int{"": 0, "low": 1, "medium": 2, "high": 3, "critical": 4}

// familyWeight orders equally-reported issues: the families most likely to
// be exploitable for real go first.
var familyWeight = map[string]int{
	FamilyMemory: 3, FamilyInjection: 3, FamilyAuth: 3, FamilyPath: 2,
	FamilyCrypto: 1, FamilyInfoLeak: 1, FamilyDoS: 0, FamilyOther: 0,
}

type unionFind struct{ parent []int }

func newUnionFind(n int) *unionFind {
	p := make([]int, n)
	for i := range p {
		p[i] = i
	}
	return &unionFind{p}
}

func (u *unionFind) find(i int) int {
	for u.parent[i] != i {
		u.parent[i] = u.parent[u.parent[i]] // path halving
		i = u.parent[i]
	}
	return i
}

func (u *unionFind) union(a, b int) {
	ra, rb := u.find(a), u.find(b)
	if ra == rb {
		return
	}
	if ra < rb {
		u.parent[rb] = ra
	} else {
		u.parent[ra] = rb
	}
}
