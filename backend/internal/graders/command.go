package graders

// The command grader: pass iff a check command exits 0. BUILD_GUIDE step 4.
//
// Tampering: the check runs against the workspace the agent just wrote, so
// an agent could edit the tests to make them pass. The defence is to stage
// the check's files again after the agent exits, from the original task
// source (the task repo at its ref, or the task's own files), over whatever
// the agent left, and only then run the check. Today the check command
// itself comes from the task spec, which the agent can't change, but any
// test files it runs are workspace files.

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
)

// OutputTailBytes is how much of a check's output a grade keeps: the end,
// where the failing assertion is.
const OutputTailBytes = 4096

type CommandGrader struct {
	Spec config.GraderSpec
}

func (g *CommandGrader) Name() string { return g.Spec.Name }

// Grade runs Spec.Command (or the task's Check when that's empty) in the
// trial sandbox with Spec.Timeout.
//
//   - exit 0 -> passed, score 1; non-zero -> not passed, score 0
//   - Details: exit_code, duration_ms, and the LAST 4 KB of output
//   - no command at all -> Passed nil with Details["reason"]: "ungradable"
//     and "failed" are different facts
//   - timeout -> not passed, Details["timed_out"] = true
//
// A sandbox error other than a timeout (the container couldn't start) is
// also "couldn't grade", not "failed".
func (g *CommandGrader) Grade(ctx context.Context, gc Context) (Result, error) {
	command := g.Spec.Command
	if len(command) == 0 {
		command = gc.Task.Check
	}
	if len(command) == 0 {
		return Result{Grader: g.Name(), Details: map[string]any{
			"reason": "nothing to run: neither the grader nor the task has a check command",
		}}, nil
	}

	timeout := time.Duration(float64(g.Spec.Timeout) * float64(time.Second))
	start := time.Now()
	res, err := gc.Sandbox.Run(ctx, command, timeout, nil)
	details := map[string]any{
		"command":     command,
		"duration_ms": time.Since(start).Milliseconds(),
	}
	switch {
	case errors.Is(err, sandbox.ErrTimeout):
		details["timed_out"] = true
		return Result{Grader: g.Name(), Passed: ptr(false), Score: ptr(0.0), Details: details}, nil
	case err != nil:
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		details["reason"] = "the check could not run: " + err.Error()
		return Result{Grader: g.Name(), Details: details}, nil
	}

	details["exit_code"] = res.ExitCode
	details["output"] = tail(res.Output, OutputTailBytes)
	passed := res.ExitCode == 0
	score := 0.0
	if passed {
		score = 1
	}
	return Result{Grader: g.Name(), Passed: &passed, Score: &score, Details: details}, nil
}

// tail returns at most n bytes from the end of s, starting on a rune
// boundary so the JSON stays valid UTF-8.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return strings.ToValidUTF8(s, "")
}

func ptr[T any](v T) *T { return &v }
