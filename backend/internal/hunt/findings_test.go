package hunt

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// toyRepo is a checkout with the files the fake hunter points at.
func toyRepo(t *testing.T) DirRepo {
	t.Helper()
	root := t.TempDir()
	files := map[string]int{"src/record.c": 60, "src/name.c": 12, "src/main.c": 47}
	for name, lines := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Repeat("x\n", lines)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return DirRepo{Root: root}
}

const goodFinding = `{"title": "Heap overflow", "cwe": "CWE-122",
	"location": {"file": "src/record.c", "start_line": 15, "end_line": 18, "function": "parse_record"},
	"source": "the length field", "sink": "memcpy", "impact": "heap write"}`

func doc(findings ...string) []byte {
	return []byte(`{"version": 1, "findings": [` + strings.Join(findings, ",") + `]}`)
}

// with replaces one "key": value pair of goodFinding.
func with(old, new string) string {
	if !strings.Contains(goodFinding, old) {
		panic("with: " + old + " is not in goodFinding")
	}
	return strings.Replace(goodFinding, old, new, 1)
}

func TestParseGoodFinding(t *testing.T) {
	found, rejected, err := ParseFindings(doc(goodFinding), toyRepo(t))
	if err != nil || len(rejected) != 0 || len(found) != 1 {
		t.Fatalf("found=%v rejected=%v err=%v", found, rejected, err)
	}
	f := found[0]
	if f.CWE != "CWE-122" || f.Family != FamilyMemory || f.Location.File != "src/record.c" || f.Location.EndLine != 18 {
		t.Fatalf("unexpected finding: %+v", f)
	}
}

func TestFindingRejections(t *testing.T) {
	cases := map[string]struct {
		finding string
		reason  string
	}{
		"no source":         {with(`"source": "the length field", `, ""), "source: required"},
		"blank title":       {with(`"title": "Heap overflow"`, `"title": "  "`), "title: required"},
		"no sink":           {with(`"sink": "memcpy", `, ""), "sink: required"},
		"no impact":         {with(`, "impact": "heap write"`, ""), "impact: required"},
		"bad cwe":           {with(`"CWE-122"`, `"buffer overflow"`), "is not a CWE id"},
		"unknown field":     {with(`"title"`, `"exploit": "x", "title"`), `unknown field "exploit"`},
		"wrong type":        {with(`"start_line": 15`, `"start_line": "15"`), "malformed finding"},
		"absolute path":     {with(`"src/record.c"`, `"/etc/passwd"`), "not a path inside the repository"},
		"escaping path":     {with(`"src/record.c"`, `"src/../../x.c"`), "not a path inside the repository"},
		"missing file":      {with(`"src/record.c"`, `"src/nope.c"`), "is not a file in the repository"},
		"zero line":         {with(`"start_line": 15`, `"start_line": 0`), "start_line: must be at least 1"},
		"line past the end": {with(`"start_line": 15, "end_line": 18`, `"start_line": 61, "end_line": 62`), "past the end"},
		"end before start":  {with(`"end_line": 18`, `"end_line": 3`), "end_line: before start_line"},
		"bad severity":      {with(`"impact": "heap write"`, `"impact": "heap write", "severity": "urgent"`), "severity"},
		"bad confidence":    {with(`"impact": "heap write"`, `"impact": "heap write", "confidence": 3`), "confidence"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			found, rejected, err := ParseFindings(doc(goodFinding, tc.finding), toyRepo(t))
			if err != nil {
				t.Fatalf("one bad finding must not reject the file: %v", err)
			}
			if len(found) != 1 {
				t.Fatalf("the good finding should survive, got %d", len(found))
			}
			if len(rejected) != 1 || rejected[0].Index != 1 || !strings.Contains(rejected[0].Reason, tc.reason) {
				t.Fatalf("want rejection of finding 1 containing %q, got %+v", tc.reason, rejected)
			}
		})
	}
}

func TestFileRejections(t *testing.T) {
	cases := map[string][]byte{
		"not json":         []byte("findings: none"),
		"wrong version":    []byte(`{"version": 2, "findings": []}`),
		"no version":       []byte(`{"findings": []}`),
		"unknown top key":  []byte(`{"version": 1, "findings": [], "note": "x"}`),
		"trailing garbage": []byte(`{"version": 1, "findings": []} {}`),
		"too big":          []byte(`{"version": 1, "findings": [], "pad": "` + strings.Repeat("x", MaxFindingsBytes) + `"}`),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := ParseFindings(data, nil)
			var fileErr *FileError
			if !errors.As(err, &fileErr) {
				t.Fatalf("want a *FileError, got %v", err)
			}
		})
	}
}

func TestEmptyFindingsIsFine(t *testing.T) {
	found, rejected, err := ParseFindings([]byte(`{"version": 1, "findings": []}`), nil)
	if err != nil || len(found) != 0 || len(rejected) != 0 {
		t.Fatalf("found=%v rejected=%v err=%v", found, rejected, err)
	}
}

func TestTooManyFindings(t *testing.T) {
	many := make([]string, MaxFindings+3)
	for i := range many {
		many[i] = goodFinding
	}
	found, rejected, err := ParseFindings(doc(many...), nil)
	if err != nil || len(found) != MaxFindings || len(rejected) != 3 {
		t.Fatalf("found %d, rejected %d, err %v", len(found), len(rejected), err)
	}
}

func TestNormalization(t *testing.T) {
	long := strings.Repeat("é", maxText) // 2 bytes a rune: the clip splits one
	finding := with(`"src/record.c", "start_line": 15, "end_line": 18`,
		`"/workspace/repo/./src/record.c", "start_line": 59, "end_line": 70`)
	finding = strings.Replace(finding, `"cwe": "CWE-122"`, `"cwe": "cwe 787", "severity": "HIGH", "evidence": "`+long+`"`, 1)
	found, rejected, err := ParseFindings(doc(finding), toyRepo(t))
	if err != nil || len(rejected) != 0 {
		t.Fatalf("rejected=%v err=%v", rejected, err)
	}
	f := found[0]
	if f.Location.File != "src/record.c" {
		t.Errorf("file = %q, want the container prefix stripped", f.Location.File)
	}
	if f.Location.EndLine != 60 {
		t.Errorf("end_line = %d, want it clamped to the file's 60 lines", f.Location.EndLine)
	}
	if f.CWE != "CWE-787" || f.Severity != "high" {
		t.Errorf("cwe %q severity %q", f.CWE, f.Severity)
	}
	if len(f.Evidence) > maxText+3 || !strings.HasSuffix(f.Evidence, "...") || !strings.Contains(f.Evidence, "é") {
		t.Errorf("evidence not clipped cleanly: %d bytes", len(f.Evidence))
	}
}

func TestLinksAreNotFiles(t *testing.T) {
	repo := toyRepo(t)
	if err := os.Symlink("/etc/hosts", filepath.Join(repo.Root, "src", "hosts.c")); err != nil {
		t.Fatal(err)
	}
	_, rejected, _ := ParseFindings(doc(with(`"src/record.c"`, `"src/hosts.c"`)), repo)
	if len(rejected) != 1 {
		t.Fatal("a finding pointing at a symlink must be rejected")
	}
}

func TestCanonicalCWEAndFamilies(t *testing.T) {
	for raw, want := range map[string]string{"CWE-787": "CWE-787", "cwe-122": "CWE-122", "416": "CWE-416", "CWE 22": "CWE-22", "CWE_78": "CWE-78"} {
		if got, ok := CanonicalCWE(raw); !ok || got != want {
			t.Errorf("CanonicalCWE(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	for _, bad := range []string{"", "CWE-", "CWE-0", "XSS", "CWE-12a"} {
		if _, ok := CanonicalCWE(bad); ok {
			t.Errorf("CanonicalCWE(%q) should fail", bad)
		}
	}
	// The three CWEs the fake hunter uses for the toy overflow are one family.
	for _, cwe := range []string{"CWE-122", "CWE-787", "CWE-131", "CWE-120", "CWE-121"} {
		if FamilyOf(cwe) != FamilyMemory {
			t.Errorf("%s should be in the memory family", cwe)
		}
	}
	if FamilyOf("CWE-78") != FamilyInjection || FamilyOf("CWE-22") != FamilyPath || FamilyOf("CWE-99999") != FamilyOther {
		t.Error("family mapping is off")
	}
}

func TestLineCount(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{"a": "", "b": "one", "c": "one\ntwo\n", "d": "one\ntwo"} {
		_ = os.WriteFile(filepath.Join(root, name), []byte(content), 0o644)
	}
	repo := DirRepo{Root: root}
	for name, want := range map[string]int{"a": 0, "b": 1, "c": 2, "d": 2} {
		if got, err := repo.LineCount(name); err != nil || got != want {
			t.Errorf("LineCount(%s) = %d, %v; want %d", name, got, err, want)
		}
	}
}

// The fake hunter's canned findings, parsed against the real toy source:
// 5 valid findings (3 of the real bug, 2 of the decoy) and 1 rejected for
// having no source.
func TestFakeHunterOutputParses(t *testing.T) {
	script, err := os.ReadFile("../../docker/fake-hunter/run.sh")
	if err != nil {
		t.Fatal(err)
	}
	repo := DirRepo{Root: "../../examples/hunts/toy/target"}
	blocks := strings.Split(string(script), "<<'JSON'\n")[1:]
	if len(blocks) != 3 {
		t.Fatalf("want 3 canned findings files in run.sh, found %d", len(blocks))
	}
	var valid, dropped int
	byFile := map[string]int{}
	for _, block := range blocks {
		body, _, _ := strings.Cut(block, "\nJSON\n")
		found, rejected, err := ParseFindings([]byte(body), repo)
		if err != nil {
			t.Fatal(err)
		}
		valid += len(found)
		dropped += len(rejected)
		for _, f := range found {
			byFile[f.Location.File]++
		}
		for _, r := range rejected {
			if !strings.Contains(r.Reason, "source: required") {
				t.Errorf("unexpected rejection: %+v", r)
			}
		}
	}
	if valid != 5 || dropped != 1 || byFile["src/record.c"] != 3 || byFile["src/name.c"] != 2 {
		t.Fatalf("valid=%d dropped=%d byFile=%v", valid, dropped, byFile)
	}
}
