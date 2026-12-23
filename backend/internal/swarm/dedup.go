package swarm

import (
	"sort"
	"strings"
)

// Dedup merges findings that describe the same issue. It is deliberately
// simple and deterministic; an LLM-assisted pass can come once real runs
// show what it misses.
//
// Two findings merge when they name the same file, the same vulnerability
// class, and line ranges within LineSlack of each other. The class is the
// CWE's family when it has one (CWE-22 and CWE-23 are both path traversal),
// else the CWE, else the scope that reported it. Findings without lines join
// the largest group of their file and class, or form one of their own.
//
// The canonical finding of a group is its most detailed one (longest
// description plus evidence), ties going to the earliest.

// LineSlack is how far apart two findings' line ranges may be and still
// count as the same issue.
const LineSlack = 15

// DedupItem is what Dedup needs to know about a finding.
type DedupItem struct {
	File      string
	CWE       string
	Scope     string
	LineStart *int
	LineEnd   *int
	Detail    int // length of description + evidence
}

// Group is a set of items (indexes into Dedup's input) describing one issue.
type Group struct {
	Key       string
	Members   []int
	Canonical int
	LineStart *int
	LineEnd   *int
}

var cweFamilies = map[string]string{
	"CWE-22": "path-traversal", "CWE-23": "path-traversal", "CWE-35": "path-traversal",
	"CWE-36": "path-traversal", "CWE-73": "path-traversal", "CWE-59": "path-traversal",
	"CWE-77": "command-injection", "CWE-78": "command-injection", "CWE-88": "command-injection",
	"CWE-89": "sql-injection", "CWE-564": "sql-injection",
	"CWE-94": "code-injection", "CWE-95": "code-injection", "CWE-1336": "code-injection",
	"CWE-502":  "deserialization",
	"CWE-918":  "ssrf",
	"CWE-1333": "redos", "CWE-400": "redos", "CWE-407": "redos",
	"CWE-79": "xss", "CWE-80": "xss",
	"CWE-611": "xxe", "CWE-776": "xxe",
	"CWE-284": "authz", "CWE-285": "authz", "CWE-862": "authz", "CWE-863": "authz", "CWE-639": "authz",
	"CWE-287": "authn", "CWE-306": "authn",
}

// Class is the vulnerability class findings are grouped by.
func Class(cwe, scope string) string {
	if fam, ok := cweFamilies[cwe]; ok {
		return fam
	}
	if cwe != "" {
		return strings.ToLower(cwe)
	}
	if scope != "" {
		return "scope:" + scope
	}
	return "unknown"
}

// Dedup returns the groups, ordered by key and then first line.
func Dedup(items []DedupItem) []Group {
	byKey := map[string][]int{}
	var keys []string
	for i, it := range items {
		k := strings.ToLower(it.File) + "|" + Class(it.CWE, it.Scope)
		if _, ok := byKey[k]; !ok {
			keys = append(keys, k)
		}
		byKey[k] = append(byKey[k], i)
	}
	sort.Strings(keys)

	var groups []Group
	for _, k := range keys {
		var lined, unlined []int
		for _, i := range byKey[k] {
			if items[i].LineStart != nil {
				lined = append(lined, i)
			} else {
				unlined = append(unlined, i)
			}
		}
		sort.SliceStable(lined, func(a, b int) bool {
			return *items[lined[a]].LineStart < *items[lined[b]].LineStart
		})

		var keyGroups []Group
		for _, i := range lined {
			start, end := *items[i].LineStart, lineEnd(items[i])
			if n := len(keyGroups); n > 0 && start <= *keyGroups[n-1].LineEnd+LineSlack {
				g := &keyGroups[n-1]
				g.Members = append(g.Members, i)
				if end > *g.LineEnd {
					*g.LineEnd = end
				}
				continue
			}
			s, e := start, end
			keyGroups = append(keyGroups, Group{Key: k, Members: []int{i}, LineStart: &s, LineEnd: &e})
		}
		if len(unlined) > 0 {
			if len(keyGroups) == 0 {
				keyGroups = append(keyGroups, Group{Key: k})
			}
			largest := 0
			for gi := range keyGroups {
				if len(keyGroups[gi].Members) > len(keyGroups[largest].Members) {
					largest = gi
				}
			}
			keyGroups[largest].Members = append(keyGroups[largest].Members, unlined...)
		}
		groups = append(groups, keyGroups...)
	}

	for gi := range groups {
		g := &groups[gi]
		sort.Ints(g.Members)
		g.Canonical = g.Members[0]
		for _, i := range g.Members {
			if items[i].Detail > items[g.Canonical].Detail {
				g.Canonical = i
			}
		}
	}
	return groups
}

func lineEnd(it DedupItem) int {
	if it.LineEnd != nil && *it.LineEnd >= *it.LineStart {
		return *it.LineEnd
	}
	return *it.LineStart
}
