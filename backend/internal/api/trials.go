package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// GET /trials/{id} -> TrialOut, tenant-scoped (404 otherwise).
func (s *Server) getTrial(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	trial, err := s.trialFor(r.Context(), p, r)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, trialOut(trial))
	return nil
}

// GET /trials/{id}/llm-calls -> []LLMCallOut in seq order: the agent's
// trajectory as the model saw it.
func (s *Server) listLLMCalls(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	trial, err := s.trialFor(r.Context(), p, r)
	if err != nil {
		return err
	}
	rows, err := s.DB.Query(r.Context(), `SELECT * FROM llm_calls WHERE trial_id = $1 AND tenant_id = $2
		ORDER BY seq, id`, trial.ID, p.TenantID)
	if err != nil {
		return err
	}
	calls, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.LLMCall])
	if err != nil {
		return err
	}
	out := make([]LLMCallOut, len(calls))
	for i, c := range calls {
		cost, _ := c.CostUSD.Float64()
		toolCalls := []map[string]any{}
		if len(c.ToolCalls) > 0 {
			_ = json.Unmarshal(c.ToolCalls, &toolCalls)
		}
		out[i] = LLMCallOut{
			Seq: c.Seq, Provider: c.Provider, Model: c.Model, StartedAt: c.StartedAt, DurationMS: c.DurationMS,
			StatusCode: c.StatusCode, InputTokens: c.InputTokens, OutputTokens: c.OutputTokens, CostUSD: cost,
			StopReason: c.StopReason, ToolCalls: toolCalls, Error: c.Error,
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// GET /trials/{id}/grades -> []GradeOut.
func (s *Server) listGrades(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	trial, err := s.trialFor(r.Context(), p, r)
	if err != nil {
		return err
	}
	rows, err := s.DB.Query(r.Context(), `SELECT * FROM grades WHERE trial_id = $1 ORDER BY grader`, trial.ID)
	if err != nil {
		return err
	}
	grades, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.Grade])
	if err != nil {
		return err
	}
	out := make([]GradeOut, len(grades))
	for i, g := range grades {
		details := map[string]any{}
		if len(g.Details) > 0 {
			_ = json.Unmarshal(g.Details, &details)
		}
		out[i] = GradeOut{Grader: g.Grader, Passed: g.Passed, Score: g.Score, Details: details}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// GET /trials/{id}/events, as Server-Sent Events: replay trial_events after
// `last_event_id` (query) or the Last-Event-ID header, then tail until the
// trial finishes.
//
// Each event is `id: <row id>` plus one JSON `data:` line shaped
// {id, kind, ts, data, source, level}. The row id (not seq) is the cursor:
// it's what a reconnecting client sends back as Last-Event-ID. Events are
// written by other processes (runners), so the tail polls the table.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	trial, err := s.trialFor(r.Context(), p, r)
	if err != nil {
		return err
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return httpErrorf(http.StatusInternalServerError, "streaming unsupported")
	}
	lastID := parseEventID(r.URL.Query().Get("last_event_id"))
	if header := parseEventID(r.Header.Get("Last-Event-ID")); header > lastID {
		lastID = header
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no") // let proxies (Caddy, nginx) pass events through at once
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ctx := r.Context()
	ticker := time.NewTicker(sseInterval)
	defer ticker.Stop()
	idle := time.Duration(0)
	finishedFor := time.Duration(-1) // how long the trial has been seen finished
	for {
		events, err := s.eventsAfter(ctx, trial.ID, lastID)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("stream events", "trial", trial.ID, "err", err)
			}
			return nil // headers are sent; just end the stream
		}
		for _, e := range events {
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", e.ID, sseData(e)); err != nil {
				return nil
			}
			lastID = e.ID
		}
		if len(events) > 0 {
			flusher.Flush()
			idle = 0
		}
		if len(events) == sseBatch {
			continue // more to replay right away
		}

		// A finished trial's last events are flushed by its runner just
		// after the status changes, so keep tailing briefly before closing.
		if finishedFor < 0 {
			var status string
			if err := s.DB.QueryRow(ctx, `SELECT status FROM trials WHERE id = $1`, trial.ID).Scan(&status); err == nil && terminal(status) {
				finishedFor = 0
			}
		} else if len(events) == 0 {
			if finishedFor >= sseFinishGrace {
				fmt.Fprint(w, "event: end\ndata: {}\n\n")
				flusher.Flush()
				return nil
			}
		}

		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if finishedFor >= 0 {
			finishedFor += sseInterval
		}
		idle += sseInterval
		if idle >= sseKeepAlive {
			idle = 0
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return nil
			}
			flusher.Flush()
		}
	}
}

const (
	sseInterval    = time.Second
	sseKeepAlive   = 15 * time.Second
	sseFinishGrace = 3 * time.Second
	sseBatch       = 500
)

func (s *Server) eventsAfter(ctx context.Context, trialID uuid.UUID, lastID int64) ([]db.TrialEvent, error) {
	rows, err := s.DB.Query(ctx, `SELECT * FROM trial_events WHERE trial_id = $1 AND id > $2
		ORDER BY id LIMIT $3`, trialID, lastID, sseBatch)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[db.TrialEvent])
}

// sseData shapes an event for the frontend's parseStreamEvent: a log line's
// message becomes `data`; other events keep their fields, minus source and
// level, which move to the top.
func sseData(e db.TrialEvent) []byte {
	out := map[string]any{"id": e.ID, "kind": e.Kind, "ts": e.TS, "seq": e.Seq}
	var fields map[string]any
	if json.Unmarshal(e.Data, &fields) == nil {
		if src, ok := fields["source"].(string); ok {
			out["source"] = src
			delete(fields, "source")
		}
		if level, ok := fields["level"].(string); ok {
			out["level"] = level
			delete(fields, "level")
		}
		if msg, ok := fields["message"].(string); ok && len(fields) == 1 {
			out["data"] = msg
		} else {
			out["data"] = fields
		}
	} else {
		out["data"] = json.RawMessage(e.Data)
	}
	raw, _ := json.Marshal(out)
	return raw
}

func parseEventID(raw string) int64 {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id < 0 {
		return 0
	}
	return id
}

func terminal(status string) bool {
	return status == "succeeded" || status == "failed" || status == "cancelled"
}

// trialFor loads the {id} trial if it is the caller's tenant's.
func (s *Server) trialFor(ctx context.Context, p tenancy.Principal, r *http.Request) (db.Trial, error) {
	id, err := pathID(r)
	if err != nil {
		return db.Trial{}, err
	}
	rows, err := s.DB.Query(ctx, `SELECT * FROM trials WHERE id = $1 AND tenant_id = $2`, id, p.TenantID)
	if err != nil {
		return db.Trial{}, err
	}
	trial, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Trial])
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Trial{}, errNotFound
	}
	return trial, err
}

func trialOut(t db.Trial) TrialOut {
	cost, _ := t.CostUSD.Float64()
	return TrialOut{
		ID: t.ID, ExperimentID: t.ExperimentID, AgentName: t.AgentName, Model: t.Model, Seed: t.Seed,
		Status: t.Status, FailureKind: t.FailureKind, Error: t.Error, ExitCode: t.ExitCode,
		Attempts: t.Attempts, QueuedAt: t.QueuedAt, StartedAt: t.StartedAt, FinishedAt: t.FinishedAt,
		CostUSD: cost, InputTokens: t.InputTokens, OutputTokens: t.OutputTokens, LLMCalls: t.LLMCalls,
		Score: t.Score,
	}
}
