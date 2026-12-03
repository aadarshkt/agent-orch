package graders

// The command grader: pass iff a check command exits 0. BUILD_GUIDE step 4.

import (
	"context"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

type CommandGrader struct {
	Spec config.GraderSpec
}

func (g *CommandGrader) Name() string { return g.Spec.Name }

// Grade runs Spec.Command (or the task's Check when that's empty) in the
// trial sandbox with Spec.Timeout.
//
//   - exit 0 -> passed, score 1; non-zero -> not passed, score 0
//   - Details: exit_code, duration_ms, and the LAST 4 KB of output (the
//     failing assertion is at the end, and a 50 MB test log must not land in
//     a JSON column)
//   - no command at all -> Passed nil with Details["reason"], not false:
//     "ungradable" and "failed" are different facts
//   - timeout (errors.Is(err, sandbox.ErrTimeout)) -> not passed,
//     Details["timed_out"] = true
//   - the agent may have tampered with the tests; note in a comment how you'd
//     defend against that (hint: stage the check files after the agent
//     exits, from the original task source)
func (g *CommandGrader) Grade(ctx context.Context, gc Context) (Result, error) {
	return Result{}, todo.Step(4)
}
