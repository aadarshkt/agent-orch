// Package graders decides whether a trial succeeded. The agent's exit code
// never does.
//
// A grader runs after the agent exits, against the same workspace. The
// command grader re-enters the sandbox to run the task's check. More kinds
// (LLM judge, PoC reproduction for security findings) plug in through the
// same interface.
package graders

import (
	"context"
	"fmt"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
)

type Result struct {
	Grader string
	Passed *bool    // nil = could not grade (an infra problem, or nothing to run)
	Score  *float64 // 0..1
	// Details is stored as the grade's JSONB.
	Details map[string]any
}

type Context struct {
	Task      config.TaskSpec
	Sandbox   sandbox.Executor
	Workspace string // host path of the trial workspace
	// Provider starts fresh sandboxes, for graders that must not run in the
	// agent's (the PoC grader). Nil when the caller can't provide one.
	Provider sandbox.Provider
	// ScratchDir is a host directory outside the agent's workspace where a
	// grader may create workspaces for its own sandboxes.
	ScratchDir string
	// Labels go on every sandbox a grader starts, so orphan cleanup finds
	// them like the trial's own.
	Labels map[string]string
}

type Grader interface {
	Name() string
	// Grade grades one trial. Grading problems are results (Passed nil with
	// Details["reason"]), not errors; an error means the grader itself is
	// broken or unbuilt.
	Grade(ctx context.Context, gc Context) (Result, error)
}

// Build returns the grader a spec describes.
func Build(spec config.GraderSpec) (Grader, error) {
	switch spec.Type {
	case "command":
		return &CommandGrader{Spec: spec}, nil
	case "findings":
		return &FindingsGrader{Spec: spec}, nil
	case "poc":
		if spec.PoC == nil {
			return nil, fmt.Errorf("grader %q: type poc needs a poc section", spec.Name)
		}
		return &PoCGrader{Spec: spec}, nil
	}
	return nil, fmt.Errorf("unknown grader type %q", spec.Type)
}
