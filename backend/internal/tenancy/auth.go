package tenancy

// Request authentication. Every API route except /health goes through
// Authenticate (the API's auth middleware calls it); nothing reads tenant
// data without a Principal.
//
// BUILD_GUIDE step 1.

import (
	"context"
	"errors"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// ErrUnauthorized and ErrForbidden map to 401 and 403 in the API. Wrap
// them; the API sends one fixed body for every ErrUnauthorized.
var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
)

// Authenticate returns the Principal for an `Authorization: Bearer ak_...`
// header value, or an error wrapping ErrUnauthorized.
//
// Rules:
//   - missing, malformed, unknown, revoked or wrong-secret keys are all the
//     same ErrUnauthorized, so a caller can't tell which check failed;
//   - a gateway key (gk_) is never accepted here;
//   - update last_used_at, but not on every request (think about write
//     amplification at 1000 req/s: once a minute per key is plenty).
func Authenticate(ctx context.Context, q db.DBTX, authorization string) (Principal, error) {
	return Principal{}, todo.Step(1)
}

// Authorize returns nil when p has at least role, else an error wrapping
// ErrForbidden.
func Authorize(p Principal, role string) error {
	return todo.Step(1)
}
