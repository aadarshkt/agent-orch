// Package todo marks the pieces of the platform that are still to be built.
//
// A stub returns todo.Step(n) as its error or, when its signature has no
// error to return, panics with it. Both carry ErrNotBuilt, so callers can
// tell "not built yet" apart from "built and wrong":
//
//   - the API answers 501 with the step that builds the route;
//   - the orch CLI prints "not built yet" and exits 3;
//   - spec tests skip instead of failing (see internal/spectest).
//
// When you build a stub, delete the todo call; nothing else needs updating.
package todo

import (
	"errors"
	"fmt"
)

// ErrNotBuilt is what every stub's error wraps.
var ErrNotBuilt = errors.New("not built yet")

type notBuilt struct{ where string }

func (e notBuilt) Error() string { return "TODO(you): BUILD_GUIDE " + e.where }
func (e notBuilt) Unwrap() error { return ErrNotBuilt }

// Step is the error of a stub that BUILD_GUIDE step n builds.
func Step(n int) error { return notBuilt{fmt.Sprintf("step %d", n)} }

// Later is the error of a stub from BUILD_GUIDE's "After the core" list.
func Later(what string) error { return notBuilt{"after the core: " + what} }

// FromPanic returns the not-built error carried by a recovered panic value,
// or nil when the panic was something else.
func FromPanic(v any) error {
	if err, ok := v.(error); ok && errors.Is(err, ErrNotBuilt) {
		return err
	}
	return nil
}
