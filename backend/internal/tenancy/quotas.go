package tenancy

// Per-tenant limits checked before work is accepted. BUILD_GUIDE step 2
// (the queued-trials cap) and step 13 (the monthly budget).

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
)

// ErrQuotaExceeded is wrapped by CheckCanSubmit's refusals.
var ErrQuotaExceeded = errors.New("quota exceeded")

// MaxQueuedTrials caps a tenant's queued trials, so a runaway script can't
// fill the table. Queued work is cheap; it's the scheduler's job to bound
// how much runs at once.
const MaxQueuedTrials = 100_000

// CheckCanSubmit returns an error wrapping ErrQuotaExceeded if queuing
// trialCount more trials breaks a limit.
//
// Limits to enforce: the tenant's monthly budget (spent this month plus the
// estimate) and a cap on queued trials. Concurrency is NOT checked here:
// queued work is fine, the scheduler enforces how much runs at once.
func CheckCanSubmit(ctx context.Context, q db.DBTX, tenantID uuid.UUID, trialCount int, estimatedUSD float64) error {
	var queued int
	err := q.QueryRow(ctx, `SELECT count(*) FROM trials WHERE tenant_id = $1 AND status = 'queued'`,
		tenantID).Scan(&queued)
	if err != nil {
		return fmt.Errorf("count queued trials: %w", err)
	}
	if queued+trialCount > MaxQueuedTrials {
		return fmt.Errorf("%w: %d trials already queued, %d more would pass the cap of %d",
			ErrQuotaExceeded, queued, trialCount, MaxQueuedTrials)
	}

	// The monthly budget: what this month's trials have spent, plus what
	// this submission may spend at most. Unset means no budget.
	var budget, spent decimal.NullDecimal
	err = q.QueryRow(ctx, `SELECT t.monthly_budget_usd,
		(SELECT coalesce(sum(cost_usd), 0) FROM trials
		 WHERE tenant_id = t.id AND queued_at >= date_trunc('month', now()))
		FROM tenants t WHERE t.id = $1`, tenantID).Scan(&budget, &spent)
	if err != nil {
		return fmt.Errorf("monthly spend: %w", err)
	}
	if budget.Valid {
		total := spent.Decimal.Add(decimal.NewFromFloat(estimatedUSD))
		if total.GreaterThan(budget.Decimal) {
			return fmt.Errorf("%w: $%s spent this month plus up to $%.2f for this experiment passes the monthly budget of $%s",
				ErrQuotaExceeded, spent.Decimal.StringFixed(2), estimatedUSD, budget.Decimal.StringFixed(2))
		}
	}
	return nil
}
