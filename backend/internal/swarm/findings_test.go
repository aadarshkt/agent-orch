package swarm

import (
	"strings"
	"testing"
)

func TestParseFindingsAcceptsTheContract(t *testing.T) {
	got, err := ParseFindings([]byte(`{"version": 1, "findings": [{
		"title": "Path traversal", "cwe": "CWE-22", "severity": "High",
		"file": "/workspace/repo/lib/store.py", "line_start": 12, "line_end": 18,
		"description": "d", "evidence": "e", "poc_hint": "p"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d findings", len(got))
	}
	f := got[0]
	if f.File != "lib/store.py" || f.CWE != "CWE-22" || f.Severity != "high" || *f.LineStart != 12 || *f.LineEnd != 18 {
		t.Fatalf("finding = %+v", f)
	}
}

func TestParseFindingsIsForgivingAboutShape(t *testing.T) {
	got, err := ParseFindings([]byte(`[
		{"name": "eval", "cwe": "cwe 95", "path": "./a.py:7", "line": "7"},
		{"title": "no lines", "file": "b.py", "severity": "moderate", "extra": true}]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d findings", len(got))
	}
	if got[0].Title != "eval" || got[0].File != "a.py" || got[0].CWE != "CWE-95" || *got[0].LineStart != 7 || *got[0].LineEnd != 7 {
		t.Fatalf("first = %+v", got[0])
	}
	if got[1].LineStart != nil || got[1].Severity != "medium" {
		t.Fatalf("second = %+v", got[1])
	}
}

func TestParseFindingsKeepsTheGoodOnesAndSaysWhatItDropped(t *testing.T) {
	got, err := ParseFindings([]byte(`{"findings": [
		{"title": "ok", "file": "a.py"},
		{"title": "escapes", "file": "../../etc/passwd"},
		{"file": "no-title.py"},
		"not an object"]}`))
	if len(got) != 1 || got[0].Title != "ok" {
		t.Fatalf("kept %+v", got)
	}
	if err == nil || !strings.Contains(err.Error(), "outside the repository") || !strings.Contains(err.Error(), "no title") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseFindingsRejectsGarbage(t *testing.T) {
	for _, raw := range []string{``, `nope`, `42`, `{"findings": "x"}`} {
		if _, err := ParseFindings([]byte(raw)); err == nil {
			t.Errorf("%q: want an error", raw)
		}
	}
	if got, err := ParseFindings([]byte(`{"version": 1, "findings": []}`)); err != nil || len(got) != 0 {
		t.Fatalf("empty list: %v %v", got, err)
	}
}

func TestParseFindingsCapsHowManyItKeeps(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"findings": [`)
	for i := range MaxFindingsPerTrial + 5 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"title": "t", "file": "a.py"}`)
	}
	b.WriteString(`]}`)
	got, err := ParseFindings([]byte(b.String()))
	if len(got) != MaxFindingsPerTrial || err == nil {
		t.Fatalf("kept %d, err %v", len(got), err)
	}
}

func TestNormalizeCWE(t *testing.T) {
	for in, want := range map[string]string{
		"CWE-22": "CWE-22", "cwe_22: Path Traversal": "CWE-22", " 078 ": "CWE-78", "CWE 1333": "CWE-1333",
		"Path Traversal": "path traversal", "": "",
	} {
		if got := NormalizeCWE(in); got != want {
			t.Errorf("NormalizeCWE(%q) = %q, want %q", in, got, want)
		}
	}
}
