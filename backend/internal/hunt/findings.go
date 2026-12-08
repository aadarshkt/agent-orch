// Package hunt runs vulnerability hunts: a swarm of agents hunts one
// repository at one commit, their findings are merged into issues, and each
// issue is verified by a proof-of-concept the platform runs itself.
//
// A hunt is a pipeline of ordinary experiments (docs/HUNT_BUILD_GUIDE.md):
//
//	hunting    one trial per focus x hunter model x seed; each hunter writes
//	           out/findings.json, which the findings grader parses
//	deduping   findings that describe the same bug become one issue
//	verifying  one trial per issue; the verifier writes a PoC, which the PoC
//	           grader runs in a fresh sandbox against the target
//	reporting  the funnel, the cost and, for a benchmark, whether the known
//	           bug was found
//
// This file is the findings contract: what a hunter must write, and the
// parser that turns that untrusted file into findings or reasons.
package hunt

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/aadarshkt/agent-orch/backend/internal/fsutil"
)

// FindingsFile is where a hunter writes its findings, relative to the
// workspace.
const FindingsFile = "out/findings.json"

// Limits on a findings file. The file is the agent's output, so it is
// untrusted: nothing about it may be unbounded.
const (
	MaxFindingsBytes = 256 << 10
	MaxFindings      = 50
	maxTitle         = 200
	maxIdent         = 300  // file paths and function names
	maxText          = 4000 // source, sink, impact, evidence, ...
	maxPathSteps     = 20
	maxPathStep      = 500
	// maxSourceBytes bounds how much of a repo file is read to count lines.
	maxSourceBytes = 16 << 20
)

// Location is where a finding says the bug is.
type Location struct {
	File      string `json:"file"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Function  string `json:"function,omitempty"`
}

// Finding is one hunter's claim of a vulnerability.
//
// Source (where attacker input enters) is required on purpose: a hunter that
// can't say how attacker input reaches the bug usually doesn't have one.
type Finding struct {
	Title         string   `json:"title"`
	CWE           string   `json:"cwe"`
	Location      Location `json:"location"`
	Source        string   `json:"source"`
	Sink          string   `json:"sink"`
	Path          []string `json:"path,omitempty"`
	Preconditions string   `json:"preconditions,omitempty"`
	Impact        string   `json:"impact"`
	Severity      string   `json:"severity,omitempty"`
	Confidence    *float64 `json:"confidence,omitempty"`
	Evidence      string   `json:"evidence,omitempty"`
	// Family is the coarse bug family of CWE, set by the parser (see
	// FamilyOf). Dedup compares families, not CWEs.
	Family string `json:"family"`
}

// Rejection is a finding the parser dropped, and why.
type Rejection struct {
	Index  int    `json:"index"`
	Title  string `json:"title,omitempty"`
	Reason string `json:"reason"`
}

// Repo answers questions about the checkout a finding points into. A nil
// Repo skips the checks that need one.
type Repo interface {
	// LineCount returns the number of lines in the file at rel (a clean,
	// relative path), or an error when there is no such regular file.
	LineCount(rel string) (int, error)
}

// DirRepo is a checkout on disk.
type DirRepo struct{ Root string }

// LineCount counts the lines of a regular file inside the checkout. A link,
// or a path that resolves outside the checkout, is not a file in it.
func (d DirRepo) LineCount(rel string) (int, error) {
	full, err := fsutil.ResolveInside(d.Root, rel)
	if err != nil {
		return 0, err
	}
	info, err := os.Lstat(full)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("not a regular file")
	}
	f, err := os.Open(full)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	reader := bufio.NewReader(io.LimitReader(f, maxSourceBytes))
	lines := 0
	var last byte = '\n'
	for {
		chunk, err := reader.ReadSlice('\n')
		if len(chunk) > 0 {
			last = chunk[len(chunk)-1]
			if last == '\n' {
				lines++
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			break
		}
	}
	if last != '\n' {
		lines++ // a last line without a newline still counts
	}
	return lines, nil
}

// FileError is a findings file rejected as a whole.
type FileError struct{ Reason string }

func (e *FileError) Error() string { return "findings file rejected: " + e.Reason }

// findingsDoc is the file's top level. Findings stay raw so each one is
// decoded (and rejected) on its own.
type findingsDoc struct {
	Version  int               `json:"version"`
	Findings []json.RawMessage `json:"findings"`
}

// ParseFindings parses a findings file. A problem with one finding drops
// that finding with a Rejection; a problem with the file itself (too big,
// not JSON, wrong version) is a *FileError and nothing in it is kept.
// Neither fails the trial: the trial ran, and its output was poor.
func ParseFindings(data []byte, repo Repo) ([]Finding, []Rejection, error) {
	if len(data) > MaxFindingsBytes {
		return nil, nil, &FileError{fmt.Sprintf("%d bytes, over the limit of %d", len(data), MaxFindingsBytes)}
	}
	var doc findingsDoc
	if err := decodeStrict(data, &doc); err != nil {
		return nil, nil, &FileError{"not a findings document: " + err.Error()}
	}
	if doc.Version != 1 {
		return nil, nil, &FileError{fmt.Sprintf("version %d is not supported (want 1)", doc.Version)}
	}

	var found []Finding
	var rejected []Rejection
	for i, raw := range doc.Findings {
		if i >= MaxFindings {
			rejected = append(rejected, Rejection{Index: i, Reason: fmt.Sprintf("over the limit of %d findings per file", MaxFindings)})
			continue
		}
		var f Finding
		if err := decodeStrict(raw, &f); err != nil {
			rejected = append(rejected, Rejection{Index: i, Reason: "malformed finding: " + err.Error()})
			continue
		}
		if reason := f.normalize(repo); reason != "" {
			rejected = append(rejected, Rejection{Index: i, Title: clip(f.Title, maxTitle), Reason: reason})
			continue
		}
		found = append(found, f)
	}
	return found, rejected, nil
}

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

var severities = map[string]bool{"low": true, "medium": true, "high": true, "critical": true}

// normalize checks a decoded finding and puts it in canonical form. It
// returns the reason to reject it, or "".
//
// Identifiers (title, file, function, CWE) that are too long are refused:
// they are compared and displayed, so a mangled one is worse than none.
// Free text that is too long is clipped instead: a verbose but real finding
// shouldn't be lost over its evidence.
func (f *Finding) normalize(repo Repo) string {
	f.Title = strings.TrimSpace(f.Title)
	f.Source = strings.TrimSpace(f.Source)
	f.Sink = strings.TrimSpace(f.Sink)
	f.Impact = strings.TrimSpace(f.Impact)
	switch {
	case f.Title == "":
		return "title: required"
	case len(f.Title) > maxTitle:
		return fmt.Sprintf("title: longer than %d bytes", maxTitle)
	case f.Source == "":
		return "source: required (where does attacker-controlled input enter?)"
	case f.Sink == "":
		return "sink: required"
	case f.Impact == "":
		return "impact: required"
	}

	cwe, ok := CanonicalCWE(f.CWE)
	if !ok {
		return fmt.Sprintf("cwe: %q is not a CWE id (want e.g. CWE-787)", clip(f.CWE, 40))
	}
	f.CWE = cwe
	f.Family = FamilyOf(cwe)

	f.Severity = strings.ToLower(strings.TrimSpace(f.Severity))
	if f.Severity != "" && !severities[f.Severity] {
		return fmt.Sprintf("severity: %q is not one of low, medium, high, critical", clip(f.Severity, 40))
	}
	if f.Confidence != nil && (*f.Confidence < 0 || *f.Confidence > 1) {
		return "confidence: must be between 0 and 1"
	}

	if reason := f.Location.normalize(repo); reason != "" {
		return reason
	}

	f.Source = clip(f.Source, maxText)
	f.Sink = clip(f.Sink, maxText)
	f.Impact = clip(f.Impact, maxText)
	f.Preconditions = clip(strings.TrimSpace(f.Preconditions), maxText)
	f.Evidence = clip(strings.TrimSpace(f.Evidence), maxText)
	if len(f.Path) > maxPathSteps {
		f.Path = f.Path[:maxPathSteps]
	}
	for i := range f.Path {
		f.Path[i] = clip(strings.TrimSpace(f.Path[i]), maxPathStep)
	}
	return ""
}

// containerRepo is where the repo sits inside the sandbox; agents often
// report paths as they saw them there.
const containerRepo = "/workspace/repo/"

func (l *Location) normalize(repo Repo) string {
	file := strings.TrimSpace(l.File)
	file = strings.TrimPrefix(file, containerRepo)
	file = strings.TrimPrefix(file, "./")
	if file == "" {
		return "location.file: required"
	}
	if len(file) > maxIdent {
		return fmt.Sprintf("location.file: longer than %d bytes", maxIdent)
	}
	clean := path.Clean(file)
	if strings.HasPrefix(file, "/") || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") ||
		strings.ContainsAny(file, "\\\x00") {
		return fmt.Sprintf("location.file: %q is not a path inside the repository", file)
	}
	l.File = clean
	l.Function = strings.TrimSpace(l.Function)
	if len(l.Function) > maxIdent {
		return fmt.Sprintf("location.function: longer than %d bytes", maxIdent)
	}

	if l.StartLine < 1 {
		return "location.start_line: must be at least 1"
	}
	if l.EndLine == 0 {
		l.EndLine = l.StartLine
	}
	if l.EndLine < l.StartLine {
		return "location.end_line: before start_line"
	}
	if repo == nil {
		return ""
	}
	lines, err := repo.LineCount(l.File)
	if err != nil {
		return fmt.Sprintf("location.file: %q is not a file in the repository", l.File)
	}
	if l.StartLine > lines {
		return fmt.Sprintf("location.start_line: %d is past the end of %s (%d lines)", l.StartLine, l.File, lines)
	}
	if l.EndLine > lines {
		l.EndLine = lines // an off-by-one at the end of a file isn't worth a rejection
	}
	return ""
}

var cweRE = regexp.MustCompile(`^(?i:cwe)?[\s:_-]*(\d{1,5})$`)

// CanonicalCWE turns "CWE-787", "cwe 787" or "787" into "CWE-787".
func CanonicalCWE(raw string) (string, bool) {
	m := cweRE.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n == 0 {
		return "", false
	}
	return "CWE-" + strconv.Itoa(n), true
}

// Bug families. Two hunters rarely pick the same CWE for the same bug (a
// heap overflow is CWE-122 to one, CWE-787 to the next and CWE-131 to a
// third), so dedup compares these instead.
const (
	FamilyMemory    = "memory"    // out-of-bounds access, use-after-free, integer errors that size memory
	FamilyInjection = "injection" // command, SQL, code, template, deserialization
	FamilyPath      = "path"      // traversal, link following
	FamilyAuth      = "auth"      // missing or broken authentication and authorization
	FamilyCrypto    = "crypto"
	FamilyDoS       = "dos" // unbounded resource use, infinite loops
	FamilyInfoLeak  = "info-leak"
	FamilyOther     = "other"
)

var familyOf = map[int]string{}

func init() {
	add := func(family string, cwes ...int) {
		for _, c := range cwes {
			familyOf[c] = family
		}
	}
	add(FamilyMemory,
		118, 119, 120, 121, 122, 123, 124, 125, 126, 127, 129, 130, 131, 134, 170, 190, 191, 193,
		415, 416, 457, 466, 467, 468, 476, 590, 680, 681, 761, 762, 763, 786, 787, 788, 805, 806, 822, 823, 824, 825)
	add(FamilyInjection, 74, 77, 78, 79, 88, 89, 90, 91, 93, 94, 95, 96, 113, 502, 611, 643, 917, 943, 1236, 1336)
	add(FamilyPath, 22, 23, 24, 35, 36, 41, 59, 61, 73, 434)
	add(FamilyAuth, 250, 269, 284, 285, 287, 288, 290, 294, 306, 307, 352, 384, 425, 613, 639, 640, 862, 863, 918)
	add(FamilyCrypto, 295, 296, 297, 310, 311, 312, 319, 320, 321, 322, 323, 324, 325, 326, 327, 328, 329, 330, 331,
		335, 336, 337, 338, 347, 354, 759, 760, 916)
	add(FamilyDoS, 400, 401, 404, 674, 770, 772, 789, 834, 835, 1333)
	add(FamilyInfoLeak, 200, 201, 203, 208, 209, 215, 532, 538, 548)
}

// FamilyOf returns a canonical CWE's family; unknown CWEs are "other".
func FamilyOf(cwe string) string {
	n, err := strconv.Atoi(strings.TrimPrefix(cwe, "CWE-"))
	if err != nil {
		return FamilyOther
	}
	if f, ok := familyOf[n]; ok {
		return f
	}
	return FamilyOther
}

// clip cuts s to at most n bytes, dropping a rune the cut split, and marks
// the cut.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}
