// Package tenancy is who is calling and what they may do: API keys,
// authentication, roles, quotas and encrypted tenant secrets.
package tenancy

import (
	"context"
	"slices"

	"github.com/google/uuid"
)

// Roles in increasing order of power.
var Roles = []string{"viewer", "member", "owner"}

// Principal is who is making a request. Every tenant-scoped query filters on
// TenantID.
type Principal struct {
	TenantID uuid.UUID
	KeyID    uuid.UUID
	Role     string
	UserID   *uuid.UUID
}

// Can reports whether the principal has at least role
// (viewer < member < owner). An unknown role grants nothing.
func (p Principal) Can(role string) bool {
	have, want := slices.Index(Roles, p.Role), slices.Index(Roles, role)
	return have >= 0 && want >= 0 && have >= want
}

type principalKey struct{}

// WithPrincipal returns ctx carrying p; the API's auth middleware calls it.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the principal the auth middleware put on ctx.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
