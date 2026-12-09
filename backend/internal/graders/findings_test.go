package graders

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/hunt"
)

func findingsWorkspace(t *testing.T, findings string) string {
	t.Helper()
	ws := t.TempDir()
	for name, content := range map[string]string{"repo/src/a.c": strings.Repeat("x\n", 30), "out/findings.json": findings} {
		if content == "" {
			continue
		}
		p := filepath.Join(ws, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

func gradeFindings(t *testing.T, ws string) Result {
	t.Helper()
	g, err := Build(config.GraderSpec{Type: "findings", Name: "findings"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := g.Grade(context.Background(), Context{Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestFindingsGrader(t *testing.T) {
	ws := findingsWorkspace(t, `{"version": 1, "findings": [
		{"title": "t", "cwe": "CWE-787", "location": {"file": "src/a.c", "start_line": 3},
		 "source": "s", "sink": "k", "impact": "i"},
		{"title": "no source", "cwe": "CWE-787", "location": {"file": "src/a.c", "start_line": 3},
		 "sink": "k", "impact": "i"}]}`)
	res := gradeFindings(t, ws)
	if res.Passed == nil || !*res.Passed || res.Score != nil {
		t.Fatalf("passed=%v score=%v", res.Passed, res.Score)
	}
	if found := res.Details["findings"].([]hunt.Finding); len(found) != 1 || found[0].Family != hunt.FamilyMemory {
		t.Fatalf("findings: %+v", found)
	}
	if rejected := res.Details["rejected"].([]hunt.Rejection); len(rejected) != 1 {
		t.Fatalf("rejected: %+v", rejected)
	}
}

func TestFindingsGraderFailures(t *testing.T) {
	missing := findingsWorkspace(t, "")
	if res := gradeFindings(t, missing); *res.Passed || !strings.Contains(res.Details["file_error"].(string), "didn't write it") {
		t.Fatalf("missing file: %+v", res)
	}
	bad := findingsWorkspace(t, "not json")
	if res := gradeFindings(t, bad); *res.Passed || !strings.Contains(res.Details["file_error"].(string), "findings file rejected") {
		t.Fatalf("bad file: %+v", res)
	}
	link := findingsWorkspace(t, "")
	_ = os.MkdirAll(filepath.Join(link, "out"), 0o755)
	_ = os.Symlink("/etc/hosts", filepath.Join(link, "out", "findings.json"))
	// Refused either as a link escaping the workspace or as not a regular file.
	if res := gradeFindings(t, link); *res.Passed || res.Details["file_error"] == "" {
		t.Fatalf("link: %+v", res)
	}
}
