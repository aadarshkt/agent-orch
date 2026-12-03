package gateway

// Cost of a model call. BUILD_GUIDE step 7.

import (
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// CostUSD is the USD cost of one call, from a per-model price table (USD per
// million tokens).
//
// Keep the table in a YAML file under backend/config/ so prices can change
// without a code change (go:embed it, or read it at startup). Unknown model:
// return zero and let the caller flag the record; an unpriced model must not
// break a running trial.
func CostUSD(provider, model string, inputTokens, outputTokens, cachedInputTokens int) decimal.Decimal {
	panic(todo.Step(7))
}
