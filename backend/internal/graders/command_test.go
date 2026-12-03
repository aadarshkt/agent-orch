package graders

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
)

type brokenSandbox struct{}

func (brokenSandbox) Run(context.Context, []string, time.Duration, func(string)) (sandbox.Result, error) {
	return sandbox.Result{}, errors.New("docker: daemon unreachable")
}

func TestASandboxErrorIsUngradableNotFailed(t *testing.T) {
	g := &CommandGrader{Spec: config.GraderSpec{Type: "command", Name: "c", Timeout: 10}}
	res, err := g.Grade(context.Background(), Context{Task: config.TaskSpec{Check: []string{"true"}}, Sandbox: brokenSandbox{}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed != nil || res.Details["reason"] == nil {
		t.Fatalf("result = %+v", res)
	}
}

func TestTailKeepsValidUTF8(t *testing.T) {
	s := strings.Repeat("é", 3000) // 2 bytes each
	out := tail(s, 4095)
	if !utf8.ValidString(out) || len(out) > 4095 {
		t.Fatalf("tail is %d bytes, valid %v", len(out), utf8.ValidString(out))
	}
}
