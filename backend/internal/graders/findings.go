package graders

// The findings grader: parse a hunter's out/findings.json (internal/hunt)
// and keep the result as the grade, so the hunt reconciler reads findings
// from the database rather than from artifact storage.
//
// Passed means "the hunter wrote a findings file the parser accepted", not
// "it found something": an empty list is a fine answer. Score stays nil, so
// the trial's score isn't a findings count.
//
// The repo the parser checks paths against is the workspace copy, which the
// agent could have edited; a finding about a file the agent invented still
// has to survive verification, which runs on a clean build.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/hunt"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
)

type FindingsGrader struct {
	Spec config.GraderSpec
}

func (g *FindingsGrader) Name() string { return g.Spec.Name }

// Grade's details: "findings" (the kept findings), "rejected" (dropped ones
// with reasons) and, when the file as a whole was refused, "file_error".
func (g *FindingsGrader) Grade(_ context.Context, gc Context) (Result, error) {
	fail := func(reason string) (Result, error) {
		return Result{Grader: g.Name(), Passed: ptr(false), Details: map[string]any{
			"file_error": reason, "findings": []hunt.Finding{}, "rejected": []hunt.Rejection{},
		}}, nil
	}
	data, err := readWorkspaceFile(gc.Workspace, hunt.FindingsFile, hunt.MaxFindingsBytes)
	if err != nil {
		return fail(err.Error())
	}
	found, rejected, err := hunt.ParseFindings(data, hunt.DirRepo{Root: filepath.Join(gc.Workspace, "repo")})
	if err != nil {
		return fail(err.Error())
	}
	if found == nil {
		found = []hunt.Finding{}
	}
	if rejected == nil {
		rejected = []hunt.Rejection{}
	}
	return Result{Grader: g.Name(), Passed: ptr(true), Details: map[string]any{
		"findings": found, "rejected": rejected,
	}}, nil
}

// readWorkspaceFile reads a regular file the agent left in its workspace,
// refusing links (and paths through them) and anything over limit bytes.
// The errors are worded for a grade's details.
func readWorkspaceFile(workspace, rel string, limit int64) ([]byte, error) {
	full, err := sandbox.ResolveInside(workspace, rel)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", rel, err)
	}
	info, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: the agent didn't write it", rel)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %v", rel, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", rel)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s: %d bytes, over the limit of %d", rel, info.Size(), limit)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", rel, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: over the limit of %d bytes", rel, limit)
	}
	return data, nil
}
