package spec

// Milestone 6: the command grader. BUILD_GUIDE step 4.

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/graders"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
	"github.com/aadarshkt/agent-orch/backend/internal/spectest"
)

type ranCommand struct {
	command []string
	timeout time.Duration
}

type fakeSandbox struct {
	exitCode int
	output   string
	timeout  bool
	ran      []ranCommand
}

func (f *fakeSandbox) Run(_ context.Context, command []string, timeout time.Duration, _ func(string)) (sandbox.Result, error) {
	f.ran = append(f.ran, ranCommand{command, timeout})
	if f.timeout {
		return sandbox.Result{}, fmt.Errorf("%w after %s", sandbox.ErrTimeout, timeout)
	}
	return sandbox.Result{ExitCode: f.exitCode, Output: f.output}, nil
}

func gradeCtx(sb *fakeSandbox, check ...string) graders.Context {
	if check == nil {
		check = []string{"pytest", "-q"}
	}
	return graders.Context{Task: config.TaskSpec{ID: "t", Prompt: "p", Check: check}, Sandbox: sb, Workspace: "/tmp/ws"}
}

func grade(t *testing.T, spec config.GraderSpec, gc graders.Context) graders.Result {
	t.Helper()
	g, err := graders.Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	result, err := g.Grade(context.Background(), gc)
	spectest.Must(t, err)
	return result
}

func commandSpec() config.GraderSpec {
	return config.GraderSpec{Type: "command", Name: "tests", Timeout: config.DefaultGraderTimeout}
}

func TestPassAndFail(t *testing.T) {
	ok := grade(t, commandSpec(), gradeCtx(&fakeSandbox{exitCode: 0}))
	if ok.Grader != "tests" || ok.Passed == nil || !*ok.Passed || ok.Score == nil || *ok.Score != 1 {
		t.Fatalf("pass = %+v", ok)
	}
	if fmt.Sprint(ok.Details["exit_code"]) != "0" {
		t.Fatalf("details = %v", ok.Details)
	}
	bad := grade(t, commandSpec(), gradeCtx(&fakeSandbox{exitCode: 1}))
	if bad.Passed == nil || *bad.Passed || bad.Score == nil || *bad.Score != 0 {
		t.Fatalf("fail = %+v", bad)
	}
}

func TestTaskCheckAndOverride(t *testing.T) {
	spec := commandSpec()
	spec.Timeout = 120
	sb := &fakeSandbox{}
	grade(t, spec, gradeCtx(sb))
	if !reflect.DeepEqual(sb.ran, []ranCommand{{[]string{"pytest", "-q"}, 2 * time.Minute}}) {
		t.Fatalf("ran %v", sb.ran)
	}
	override := commandSpec()
	override.Command = []string{"make", "test"}
	sb = &fakeSandbox{}
	grade(t, override, gradeCtx(sb))
	if len(sb.ran) == 0 || !reflect.DeepEqual(sb.ran[0].command, []string{"make", "test"}) {
		t.Fatalf("ran %v", sb.ran)
	}
}

func TestNoCommandIsUngradableNotFailed(t *testing.T) {
	result := grade(t, commandSpec(), gradeCtx(&fakeSandbox{}, []string{}...))
	if result.Passed != nil || result.Details["reason"] == nil || result.Details["reason"] == "" {
		t.Fatalf("result = %+v", result)
	}
}

func TestTimeoutFailsWithFlag(t *testing.T) {
	result := grade(t, commandSpec(), gradeCtx(&fakeSandbox{timeout: true}))
	if result.Passed == nil || *result.Passed || result.Details["timed_out"] != true {
		t.Fatalf("result = %+v", result)
	}
}

func TestOutputIsTailOnly(t *testing.T) {
	sb := &fakeSandbox{exitCode: 1, output: strings.Repeat("x", 100_000) + "AssertionError: boom"}
	result := grade(t, commandSpec(), gradeCtx(sb))
	out, _ := result.Details["output"].(string)
	if len(out) > 4096 || !strings.HasSuffix(out, "AssertionError: boom") {
		t.Fatalf("output is %d bytes, ends %q", len(out), out[max(0, len(out)-30):])
	}
}
