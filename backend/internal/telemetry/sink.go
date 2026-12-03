// Package telemetry is trace data: what happened inside a trial, at volume.
//
// At 1000 sandboxes each printing a few lines a second, writing one row per
// line is thousands of commits a second. Callers emit into a Sink instead;
// the sink batches. Today that's Postgres; later it can be ClickHouse or
// object storage without touching any caller.
package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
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
// Two triggers: a batch is written when the buffer reaches BatchSize
// records, or every FlushInterval, whichever comes first (Run is the
// goroutine that does it). The buffer is bounded at MaxBuffered: when the
// database falls behind, log lines are dropped first (a new one is refused,
// or the oldest one makes room for a status event), and each trial gets a
// note saying how many of its lines were lost. Status events and model calls
// are never dropped for log lines' sake.
//
// BUILD_GUIDE step 5 (simple: Emit appends, Flush inserts) and step 9 (the
// triggers and backpressure).
type PostgresBatchSink struct {
	DB            *pgxpool.Pool
	BatchSize     int
	FlushInterval time.Duration
	MaxBuffered   int

	mu       sync.Mutex
	events   []TrialEvent
	llmCalls []LLMCall
	dropped  map[uuid.UUID]*droppedLines
	kick     chan struct{}
	flushMu  sync.Mutex // one write at a time, so batches land in order
}

type droppedLines struct {
	tenantID uuid.UUID
	count    int
	lastSeq  int
}

func NewPostgresBatchSink(pool *pgxpool.Pool) *PostgresBatchSink {
	return &PostgresBatchSink{
		DB:            pool,
		BatchSize:     500,
		FlushInterval: 200 * time.Millisecond,
		MaxBuffered:   50_000,
		dropped:       map[uuid.UUID]*droppedLines{},
		kick:          make(chan struct{}, 1),
	}
}

// Emit queues an event without blocking; see the type's comment for what
// happens when the buffer is full.
func (s *PostgresBatchSink) Emit(e TrialEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full() {
		if e.Kind == "log" || !s.evictOldestLog() {
			if e.Kind == "log" {
				s.countDropped(e)
				return
			}
			// Nothing left to evict: a status event still goes in, past
			// the bound, rather than be lost.
		}
	}
	s.events = append(s.events, e)
	s.maybeKick()
}

func (s *PostgresBatchSink) EmitLLMCall(c LLMCall) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full() {
		s.evictOldestLog()
	}
	s.llmCalls = append(s.llmCalls, c)
	s.maybeKick()
}

func (s *PostgresBatchSink) full() bool {
	return s.MaxBuffered > 0 && len(s.events)+len(s.llmCalls) >= s.MaxBuffered
}

// evictOldestLog drops the oldest buffered log line; false if there is none.
func (s *PostgresBatchSink) evictOldestLog() bool {
	for i, e := range s.events {
		if e.Kind == "log" {
			s.countDropped(e)
			s.events = append(s.events[:i], s.events[i+1:]...)
			return true
		}
	}
	return false
}

func (s *PostgresBatchSink) countDropped(e TrialEvent) {
	if s.dropped == nil {
		s.dropped = map[uuid.UUID]*droppedLines{}
	}
	d := s.dropped[e.TrialID]
	if d == nil {
		d = &droppedLines{tenantID: e.TenantID}
		s.dropped[e.TrialID] = d
	}
	d.count++
	d.lastSeq = e.Seq
}

func (s *PostgresBatchSink) maybeKick() {
	if s.kick != nil && len(s.events)+len(s.llmCalls) >= s.BatchSize && s.BatchSize > 0 {
		select {
		case s.kick <- struct{}{}:
		default: // a flush is already due
		}
	}
}

// Run flushes on the two triggers until ctx is done, then flushes what is
// left (on a fresh, bounded context) and returns.
func (s *PostgresBatchSink) Run(ctx context.Context) {
	interval := s.FlushInterval
	if interval <= 0 {
		interval = 200 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if err := s.Flush(final); err != nil {
				slog.Error("final trace flush", "err", err)
			}
			cancel()
			return
		case <-ticker.C:
		case <-s.kick:
		}
		if err := s.Flush(ctx); err != nil && ctx.Err() == nil {
			slog.Error("trace flush", "err", err)
		}
	}
}

// Flush writes everything queued so far, each kind with one COPY. A batch
// that fails to write goes back to the front of the buffer (within its
// bound) for the next flush.
func (s *PostgresBatchSink) Flush(ctx context.Context) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	s.mu.Lock()
	events, calls := s.events, s.llmCalls
	s.events, s.llmCalls = nil, nil
	for trialID, d := range s.dropped {
		events = append(events, TrialEvent{
			TenantID: d.tenantID, TrialID: trialID, Seq: d.lastSeq, TS: time.Now().UTC(), Kind: "note",
			Data: map[string]any{"message": fmt.Sprintf("%d log lines dropped: the trace store fell behind", d.count),
				"source": "telemetry", "level": "warn"},
		})
	}
	clear(s.dropped)
	s.mu.Unlock()

	eventsErr := insertEvents(ctx, s.DB, events)
	callsErr := insertLLMCalls(ctx, s.DB, calls)
	if eventsErr != nil || callsErr != nil {
		s.mu.Lock()
		if eventsErr != nil {
			s.events = append(events, s.events...)
		}
		if callsErr != nil {
			s.llmCalls = append(calls, s.llmCalls...)
		}
		for s.full() && s.evictOldestLog() {
		}
		s.mu.Unlock()
	}
	return errors.Join(eventsErr, callsErr)
}

var eventColumns = []string{"tenant_id", "trial_id", "seq", "ts", "kind", "data"}

func insertEvents(ctx context.Context, pool *pgxpool.Pool, events []TrialEvent) error {
	if len(events) == 0 {
		return nil
	}
	rows := make([][]any, len(events))
	for i, e := range events {
		rows[i] = []any{e.TenantID, e.TrialID, e.Seq, e.TS, e.Kind, jsonValue(e.Data)}
	}
	_, err := pool.CopyFrom(ctx, pgx.Identifier{"trial_events"}, eventColumns, pgx.CopyFromRows(rows))
	if err != nil {
		return fmt.Errorf("write %d trial events: %w", len(events), err)
	}
	return nil
}

var llmCallColumns = []string{
	"tenant_id", "trial_id", "seq", "provider", "model", "started_at", "duration_ms", "status_code",
	"input_tokens", "output_tokens", "cost_usd", "stop_reason", "tool_calls", "request_key", "response_key", "error",
}

func insertLLMCalls(ctx context.Context, pool *pgxpool.Pool, calls []LLMCall) error {
	if len(calls) == 0 {
		return nil
	}
	rows := make([][]any, len(calls))
	for i, c := range calls {
		toolCalls := c.ToolCalls
		if toolCalls == nil {
			toolCalls = []map[string]any{}
		}
		rows[i] = []any{
			c.TenantID, c.TrialID, c.Seq, c.Provider, c.Model, c.StartedAt, c.DurationMS, c.StatusCode,
			c.InputTokens, c.OutputTokens, c.CostUSD, nullIfEmpty(c.StopReason), jsonValue(toolCalls),
			nullIfEmpty(c.RequestKey), nullIfEmpty(c.ResponseKey), nullIfEmpty(c.Error),
		}
	}
	_, err := pool.CopyFrom(ctx, pgx.Identifier{"llm_calls"}, llmCallColumns, pgx.CopyFromRows(rows))
	if err != nil {
		return fmt.Errorf("write %d llm calls: %w", len(calls), err)
	}
	return nil
}

// jsonValue encodes v for a JSONB column; a value that can't be encoded is
// stored as its error rather than failing the whole batch.
func jsonValue(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		raw, _ = json.Marshal(map[string]string{"unencodable": err.Error()})
	}
	return raw
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
