// Package spectest lets a spec test run against code that isn't built yet.
//
// A stub returns or panics with a todo error (internal/todo). These helpers
// turn that into t.Skip, so `go test ./spec/...` stays green and lists what
// is left to build as SKIPs. Once a stub is built, its specs run for real
// and fail like any other test when the code is wrong. Nothing to remove by
// hand when you finish a step.
package spectest

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// Guard turns a not-built panic into a skip. Defer it first thing in a spec:
//
//	defer spectest.Guard(t)
func Guard(t testing.TB) {
	if v := recover(); v != nil {
		if err := todo.FromPanic(v); err != nil {
			t.Skip(err.Error())
		}
		panic(v)
	}
}

// Must fails the test on err, except that a not-built error skips it.
func Must(t testing.TB, err error) {
	t.Helper()
	SkipIfNotBuilt(t, err)
	if err != nil {
		t.Fatal(err)
	}
}

// SkipIfNotBuilt skips when err says the code isn't built yet, and otherwise
// does nothing. Use it before asserting that a call failed.
func SkipIfNotBuilt(t testing.TB, err error) {
	t.Helper()
	if errors.Is(err, todo.ErrNotBuilt) {
		t.Skip(err.Error())
	}
}

// SkipIf501 skips when the API answered 501 (route not built yet).
func SkipIf501(t testing.TB, resp *httptest.ResponseRecorder) {
	t.Helper()
	if resp.Code == http.StatusNotImplemented {
		t.Skip("route not built yet: " + resp.Body.String())
	}
}

// Pending skips a spec whose code exists in some form already, so it would
// fail by assertion rather than by a stub (e.g. a later step deepens code an
// earlier step built). Delete the Pending line when you start that step.
func Pending(t testing.TB, step string) {
	t.Helper()
	t.Skip("pending " + step + " (delete this line in the spec when you start it)")
}
