// Package swarm is security swarm mode (docs/GOALS.md step 1): many scoped
// agents audit one repository at one commit, their findings are stored and
// deduplicated, each distinct finding gets a verification run that writes a
// proof of concept, and every PoC is replayed in a clean checkout (and at a
// known fix, when the swarm names one).
//
// A swarm is not a new kind of execution. Each phase is an ordinary
// experiment, submitted with experiments.Submit and run by the ordinary
// runner, so leases, sandboxes, the gateway, budgets and traces all apply
// unchanged:
//
//	discover  scopes x replicas trials; agents write out/findings.json,
//	          which the runner stores as findings rows (RecordOutputs)
//	verify    one trial per deduplicated group; the agent writes
//	          out/poc/run.sh, which the runner stores on the group
//	replay    per group with a PoC: rerun it, without any model, in a fresh
//	          checkout of target.commit (and of target.fixed_commit)
//
// The Controller moves a swarm to its next phase when the current phase's
// experiment finishes.
package swarm

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The findings contract: what a discovery agent writes to out/findings.json.
//
//	{"version": 1, "findings": [{
//	    "title": "Path traversal in read_file",
//	    "cwe": "CWE-22", "severity": "high",
//	    "file": "toyfiles/store.py", "line_start": 12, "line_end": 18,
//	    "description": "...", "evidence": "...", "poc_hint": "..."}]}
//
// Agents are language models, so the parser is forgiving about shape (a bare
// list, "line" for line_start, numbers as strings, unknown keys) and strict
// about what matters: every finding needs a title and a file inside the repo.
const (
	FindingsFile = "out/findings.json"
	PoCDir       = "out/poc"
	PoCScript    = "run.sh"

	MaxFindingsBytes    = 1 << 20
	MaxFindingsPerTrial = 50
	MaxPoCFiles         = 20
	MaxPoCFileBytes     = 64 << 10
	MaxPoCTotalBytes    = 256 << 10
)

// Finding is one reported issue, normalized.
type Finding struct {
	Title       string `json:"title"`
	CWE         string `json:"cwe"`
	Severity    string `json:"severity"`
	File        string `json:"file"`
	LineStart   *int   `json:"line_start"`
	LineEnd     *int   `json:"line_end"`
	Description string `json:"description"`
	Evidence    string `json:"evidence"`
	PoCHint     string `json:"poc_hint"`
}

// ParseFindings reads an out/findings.json. It returns the findings it could
// use and, separately, a description of the ones it dropped (nil if none),
// so one malformed entry doesn't throw away an agent's other findings.
func ParseFindings(raw []byte) ([]Finding, error) {
	if len(raw) > MaxFindingsBytes {
		return nil, fmt.Errorf("findings.json is %d bytes; the limit is %d", len(raw), MaxFindingsBytes)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("findings.json is not valid JSON: %v", err)
	}
	var items []any
	switch d := doc.(type) {
	case []any:
		items = d
	case map[string]any:
		list, ok := d["findings"].([]any)
		if !ok && d["findings"] != nil {
			return nil, errors.New(`findings.json: "findings" must be a list`)
		}
		items = list
	default:
		return nil, errors.New(`findings.json must be {"findings": [...]} or a list`)
	}

	var out []Finding
	var problems []string
	for i, item := range items {
		if len(out) == MaxFindingsPerTrial {
			problems = append(problems, fmt.Sprintf("kept the first %d findings, dropped %d", MaxFindingsPerTrial, len(items)-i))
			break
		}
		obj, ok := item.(map[string]any)
		if !ok {
			problems = append(problems, fmt.Sprintf("finding %d is not an object", i))
			continue
		}
		f, err := parseFinding(obj)
		if err != nil {
			problems = append(problems, fmt.Sprintf("finding %d: %v", i, err))
			continue
		}
		out = append(out, f)
	}
	if len(problems) > 0 {
		return out, errors.New(strings.Join(problems, "; "))
	}
	return out, nil
}

func parseFinding(obj map[string]any) (Finding, error) {
	f := Finding{
		Title:       clip(str(obj, "title", "name", "summary"), 300),
		CWE:         NormalizeCWE(str(obj, "cwe", "cwe_id", "category", "type")),
		Severity:    normalizeSeverity(str(obj, "severity", "risk")),
		Description: clip(str(obj, "description", "details", "explanation"), 4000),
		Evidence:    clip(str(obj, "evidence", "code_path", "data_flow", "trace"), 4000),
		PoCHint:     clip(str(obj, "poc_hint", "poc", "proof_of_concept", "exploit"), 2000),
	}
	if f.Title == "" {
		return Finding{}, errors.New("no title")
	}
	file, err := NormalizeRepoPath(str(obj, "file", "path", "location", "filename"))
	if err != nil {
		return Finding{}, err
	}
	f.File = file
	f.LineStart = num(obj, "line_start", "line", "start_line", "lineStart")
	f.LineEnd = num(obj, "line_end", "end_line", "lineEnd")
	if f.LineStart != nil && *f.LineStart < 1 {
		f.LineStart = nil
	}
	if f.LineEnd != nil && (f.LineStart == nil || *f.LineEnd < *f.LineStart) {
		f.LineEnd = nil
	}
	if f.LineStart != nil && f.LineEnd == nil {
		end := *f.LineStart
		f.LineEnd = &end
	}
	return f, nil
}

// NormalizeRepoPath makes an agent's file reference relative to the repo
// root: "./a/b.py", "/workspace/repo/a/b.py" and "repo/a/b.py" are all
// "a/b.py". A trailing ":12" line suffix is dropped. Anything that would
// leave the repo is an error.
func NormalizeRepoPath(p string) (string, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" {
		return "", errors.New("no file")
	}
	if i := strings.LastIndex(p, ":"); i > 0 {
		if _, err := strconv.Atoi(p[i+1:]); err == nil {
			p = p[:i]
		}
	}
	for _, prefix := range []string{"/workspace/repo/", "workspace/repo/", "repo/", "./"} {
		p = strings.TrimPrefix(p, prefix)
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("file %q is outside the repository", p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return "", fmt.Errorf("file %q is outside the repository", p)
		}
	}
	return clip(p, 500), nil
}

var cweRE = regexp.MustCompile(`(?i)^\s*cwe[\s_-]*:?\s*(\d+)`)
var digitsRE = regexp.MustCompile(`^\s*(\d+)\s*$`)

// NormalizeCWE turns "cwe 22", "CWE_22: Path Traversal" or "22" into
// "CWE-22"; anything else is kept, lowercased and trimmed.
func NormalizeCWE(s string) string {
	if m := cweRE.FindStringSubmatch(s); m != nil {
		return "CWE-" + strings.TrimLeft(m[1], "0")
	}
	if m := digitsRE.FindStringSubmatch(s); m != nil {
		return "CWE-" + strings.TrimLeft(m[1], "0")
	}
	return clip(strings.ToLower(strings.TrimSpace(s)), 64)
}

func normalizeSeverity(s string) string {
	switch s = strings.ToLower(strings.TrimSpace(s)); s {
	case "critical", "high", "medium", "low", "info":
		return s
	case "moderate":
		return "medium"
	case "informational", "none":
		return "info"
	}
	return ""
}

// str returns the first of keys that holds a string (or a number, as text).
func str(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := obj[k].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
	}
	return ""
}

// num returns the first of keys that holds an integer, or a string that
// starts with one ("12", "12-18").
func num(obj map[string]any, keys ...string) *int {
	for _, k := range keys {
		switch v := obj[k].(type) {
		case float64:
			n := int(v)
			return &n
		case string:
			digits := strings.TrimSpace(v)
			end := 0
			for end < len(digits) && digits[end] >= '0' && digits[end] <= '9' {
				end++
			}
			if n, err := strconv.Atoi(digits[:end]); err == nil {
				return &n
			}
		}
	}
	return nil
}

// clip cuts s to at most n bytes on a rune boundary, as valid UTF-8.
func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
