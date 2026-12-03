package telemetry

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
)

func TestPostgresSinkWritesEventsAndCalls(t *testing.T) {
	pool := dbtest.Fresh(t)
	ctx := context.Background()
	sink := NewPostgresBatchSink(pool)
	tenant, trial := uuid.New(), uuid.New()
	now := time.Now().UTC().Truncate(time.Microsecond)
	for i := range 3 {
		sink.Emit(TrialEvent{TenantID: tenant, TrialID: trial, Seq: i, TS: now, Kind: "log", Data: map[string]any{"message": "line"}})
	}
	sink.EmitLLMCall(LLMCall{TenantID: tenant, TrialID: trial, Provider: "anthropic", Model: "m", StartedAt: now,
		StatusCode: 200, InputTokens: 10, OutputTokens: 2, CostUSD: decimal.RequireFromString("0.001234"),
		ToolCalls: []map[string]any{{"name": "bash"}}})
	if err := sink.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	var events int
	var cost decimal.Decimal
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM trial_events WHERE trial_id = $1),
		(SELECT cost_usd FROM llm_calls WHERE trial_id = $1)`, trial).Scan(&events, &cost); err != nil {
		t.Fatal(err)
	}
	if events != 3 || !cost.Equal(decimal.RequireFromString("0.001234")) {
		t.Fatalf("events %d, cost %s", events, cost)
	}
	if err := sink.Flush(ctx); err != nil {
		t.Fatal("an empty flush must be a no-op:", err)
	}
}
