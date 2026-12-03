// Package telemetry is trace data: what happened inside a trial, at volume.
//
// At 1000 sandboxes each printing a few lines a second, writing one row per
// line is thousands of commits a second. Callers emit into a Sink instead;
// the sink batches. Today that's Postgres; later it can be ClickHouse or
// object storage without touching any caller.
package telemetry

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

type TrialEvent struct {
	TenantID uuid.UUID
	TrialID  uuid.UUID
	Seq      int
	TS       time.Time
	Kind     string // status | log | tool | note
	Data     any
}

type LLMCall struct {
	TenantID     uuid.UUID
	TrialID      uuid.UUID
	Seq          int
	Provider     string
	Model        string
	StartedAt    time.Time
	DurationMS   int
	StatusCode   int
	InputTokens  int
	OutputTokens int
	CostUSD      decimal.Decimal
	StopReason   string           // "" when the provider gave none
	ToolCalls    []map[string]any // [{name, args_preview}]
	RequestKey   string
	ResponseKey  string
	Error        string
}

// Sink receives trace records. Implementations must be safe for concurrent
// use: every trial goroutine and every gateway request emits into one sink.
type Sink interface {
	// Emit queues an event. It must not block on I/O and must not fail:
	// losing a log line is better than failing the trial that printed it.
	Emit(TrialEvent)
	// EmitLLMCall queues a model-call record, same rules as Emit.
	EmitLLMCall(LLMCall)
	// Flush writes everything queued so far.
	Flush(ctx context.Context) error
}

// MemorySink keeps everything in memory. For tests.
type MemorySink struct {
	mu       sync.Mutex
	events   []TrialEvent
	llmCalls []LLMCall
}

func (s *MemorySink) Emit(e TrialEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

func (s *MemorySink) EmitLLMCall(c LLMCall) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.llmCalls = append(s.llmCalls, c)
}

func (s *MemorySink) Flush(context.Context) error { return nil }

// Events returns a copy of what was emitted.
func (s *MemorySink) Events() []TrialEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]TrialEvent(nil), s.events...)
}

// LLMCalls returns a copy of what was emitted.
func (s *MemorySink) LLMCalls() []LLMCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]LLMCall(nil), s.llmCalls...)
}

// PostgresBatchSink buffers records and writes them in batches.
//
// Design it around two triggers: flush when the buffer reaches N records or
// T milliseconds have passed, whichever comes first (a goroutine with a
// time.Ticker and a channel is the usual shape). Decide what happens when
// the database is slow and the buffer keeps growing: bound it, and drop log
// lines before status events.
//
// BUILD_GUIDE step 5 (simple: Emit appends, Flush inserts) and step 9 (the
// triggers and backpressure).
type PostgresBatchSink struct {
	DB *pgxpool.Pool
}

func NewPostgresBatchSink(pool *pgxpool.Pool) *PostgresBatchSink {
	return &PostgresBatchSink{DB: pool}
}

func (s *PostgresBatchSink) Emit(TrialEvent) {
	panic(todo.Step(5))
}

func (s *PostgresBatchSink) EmitLLMCall(LLMCall) {
	panic(todo.Step(5))
}

func (s *PostgresBatchSink) Flush(context.Context) error {
	return todo.Step(5)
}
