package tenancy

// Request authentication. Every API route except /health goes through
// Authenticate (the API's auth middleware calls it); nothing reads tenant
// data without a Principal.
//
// BUILD_GUIDE step 1.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
)

// ErrUnauthorized and ErrForbidden map to 401 and 403 in the API. Wrap
// them; the API sends one fixed body for every ErrUnauthorized.
var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
)

// LastUsedResolution is how stale api_keys.last_used_at may get. Writing it
// on every request would turn every read into a write (1000 req/s means
// 1000 row updates/s on a handful of hot rows); once a minute per key is
// plenty to answer "is this key still in use?".
const LastUsedResolution = time.Minute

// Authenticate returns the Principal for an `Authorization: Bearer ak_...`
// header value, or an error wrapping ErrUnauthorized.
//
// Missing, malformed, unknown, revoked or wrong-secret keys are all the same
// ErrUnauthorized, so a caller can't tell which check failed. A gateway key
// (gk_) is never accepted here. A database failure is not an auth failure:
// it comes back as itself (a 500), so an outage doesn't look like a bad key.
func Authenticate(ctx context.Context, q db.DBTX, authorization string) (Principal, error) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(authorization), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return Principal{}, ErrUnauthorized
	}
	token = strings.TrimSpace(token)
	kind, prefix, _, err := ParseKey(token)
	if err != nil || kind != "ak" {
		return Principal{}, ErrUnauthorized
	}

	rows, err := q.Query(ctx, `SELECT * FROM api_keys WHERE prefix = $1`, prefix)
	if err != nil {
		return Principal{}, fmt.Errorf("look up api key: %w", err)
	}
	key, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.APIKey])
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, ErrUnauthorized
	}
	if err != nil {
		return Principal{}, fmt.Errorf("look up api key: %w", err)
	}
	// Verify before looking at revoked_at, so a revoked key and a wrong
	// secret take the same path.
	if !VerifyKey(token, key.KeyHash) || key.RevokedAt != nil {
		return Principal{}, ErrUnauthorized
	}

	now := time.Now()
	if key.LastUsedAt == nil || now.Sub(*key.LastUsedAt) >= LastUsedResolution {
		// The WHERE repeats the staleness check, so concurrent requests
		// don't all write.
		_, err := q.Exec(ctx, `UPDATE api_keys SET last_used_at = $2
			WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < $3)`,
			key.ID, now, now.Add(-LastUsedResolution))
		if err != nil {
			return Principal{}, fmt.Errorf("touch api key: %w", err)
		}
	}
	return Principal{TenantID: key.TenantID, KeyID: key.ID, Role: key.Role, UserID: key.UserID}, nil
}

// Authorize returns nil when p has at least role, else an error wrapping
// ErrForbidden.
func Authorize(p Principal, role string) error {
	if p.Can(role) {
		return nil
	}
	return fmt.Errorf("%w: needs role %s, have %s", ErrForbidden, role, p.Role)
}
