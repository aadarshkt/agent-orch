// Package gateway is the LLM gateway: the only way out of a sandbox, and the
// source of all agent-level observability.
//
//	sandbox --(gk_ key)--> gateway --(tenant's real key)--> provider
//	                          |
//	                          +--> telemetry.LLMCall (tokens, cost, latency, tool calls)
//	                          +--> budget check (402 once the trial's budget is spent)
//
// It runs as its own service (cmd/gateway). New takes its dependencies as
// interfaces, so tests hand it fakes instead of the database and the real
// providers.
//
// BUILD_GUIDE step 7 (non-streaming) and step 10 (streaming).
package gateway

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// Upstreams are the providers' base URLs.
var Upstreams = map[string]string{
	"anthropic":  "https://api.anthropic.com",
	"openai":     "https://api.openai.com/v1",
	"openrouter": "https://openrouter.ai/api/v1",
}

// TrialAccess is what a valid gateway key unlocks.
type TrialAccess struct {
	TenantID     uuid.UUID
	TrialID      uuid.UUID
	ProviderKeys map[string]string // provider -> real API key (decrypted tenant secret)
	BudgetUSD    decimal.NullDecimal
	SpentUSD     decimal.Decimal
}

type KeyResolver interface {
	// Resolve returns the TrialAccess for a live gateway key, or nil (and no
	// error) when the key is unknown, revoked, expired, or its trial is no
	// longer running.
	Resolve(ctx context.Context, presentedKey string) (*TrialAccess, error)
	// AddSpend adds one call's usage to the trial's running totals.
	AddSpend(ctx context.Context, trialID uuid.UUID, usd decimal.Decimal, inputTokens, outputTokens int) error
}

// New builds the gateway handler.
//
// Routes (match what SDKs send when their base URL points here):
//
//	POST /anthropic/v1/messages
//	POST /openai/v1/chat/completions
//	POST /openrouter/api/v1/chat/completions
//
// Per request:
//  1. Read the key from `x-api-key` (Anthropic) or `Authorization: Bearer`
//     (OpenAI style). Resolve it; unknown -> 401 in the provider's error
//     shape, so the agent's SDK reports it sensibly.
//  2. spent >= budget -> 402 without calling upstream.
//  3. Forward to Upstreams[provider] through upstream with the real key
//     swapped in. Strip the gk_ key from every header. Never log the real
//     key.
//  4. Streaming (`"stream": true`): pass SSE chunks through as they arrive
//     (http.Flusher), while accumulating usage from the final chunk. This is
//     the hard part; do non-streaming first, get the specs green, then
//     stream.
//  5. Emit a telemetry.LLMCall (Seq per trial, from 0), call AddSpend.
func New(resolver KeyResolver, sink telemetry.Sink, upstream *http.Client) http.Handler {
	panic(todo.Step(7))
}
