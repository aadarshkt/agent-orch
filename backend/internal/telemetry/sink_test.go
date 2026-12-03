package telemetry

import (
	"context"
	"fmt"
	"strings"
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

func TestFullBufferDropsLogLinesFirst(t *testing.T) {
	s := NewPostgresBatchSink(nil)
	s.MaxBuffered = 3
	s.BatchSize = 1000
	tenant, trial := uuid.New(), uuid.New()
	ev := func(seq int, kind string) TrialEvent {
		return TrialEvent{TenantID: tenant, TrialID: trial, Seq: seq, Kind: kind}
	}
	s.Emit(ev(0, "log"))
	s.Emit(ev(1, "log"))
	s.Emit(ev(2, "log"))
	s.Emit(ev(3, "log"))    // full: refused
	s.Emit(ev(4, "status")) // full: evicts the oldest log line
	var kinds []string
	for _, e := range s.events {
		kinds = append(kinds, fmt.Sprintf("%s%d", e.Kind, e.Seq))
	}
	if strings.Join(kinds, ",") != "log1,log2,status4" {
		t.Fatalf("buffer = %v", kinds)
	}
	if d := s.dropped[trial]; d == nil || d.count != 2 {
		t.Fatalf("dropped = %+v", d)
	}
}

func TestStatusEventsAreNeverDropped(t *testing.T) {
	s := NewPostgresBatchSink(nil)
	s.MaxBuffered = 2
	for i := range 5 {
		s.Emit(TrialEvent{Seq: i, Kind: "status"})
	}
	if len(s.events) != 5 {
		t.Fatalf("%d status events kept, want all 5", len(s.events))
	}
}

func TestBatchSizeTriggersAFlush(t *testing.T) {
	pool := dbtest.Fresh(t)
	s := NewPostgresBatchSink(pool)
	s.BatchSize = 10
	s.FlushInterval = time.Hour // only the size trigger can fire
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	trial := uuid.New()
	for i := range 10 {
		s.Emit(TrialEvent{TenantID: uuid.New(), TrialID: trial, Seq: i, TS: time.Now(), Kind: "log", Data: "x"})
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM trial_events WHERE trial_id = $1`, trial).Scan(&n)
		if n == 10 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d events written, want 10", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.Emit(TrialEvent{TenantID: uuid.New(), TrialID: trial, Seq: 10, TS: time.Now(), Kind: "status", Data: "end"})
	cancel()
	<-done // Run flushes what is left on the way out
	var n int
	_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM trial_events WHERE trial_id = $1`, trial).Scan(&n)
	if n != 11 {
		t.Fatalf("%d events after shutdown, want 11", n)
	}
}
