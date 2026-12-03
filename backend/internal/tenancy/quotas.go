package tenancy

// Per-tenant limits checked before work is accepted. BUILD_GUIDE step 2
// (the queued-trials cap) and step 13 (the monthly budget).

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// ErrQuotaExceeded is wrapped by CheckCanSubmit's refusals.
var ErrQuotaExceeded = errors.New("quota exceeded")

// CheckCanSubmit returns an error wrapping ErrQuotaExceeded if queuing
// trialCount more trials breaks a limit.
//
// Limits to enforce: the tenant's monthly budget (spent this month plus the
// estimate) and a cap on queued trials (pick one, e.g. 100k, so a runaway
// script can't fill the table). Concurrency is NOT checked here: queued work
// is fine, the scheduler enforces how much runs at once.
func CheckCanSubmit(ctx context.Context, q db.DBTX, tenantID uuid.UUID, trialCount int, estimatedUSD float64) error {
	return todo.Step(2)
}
