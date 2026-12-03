package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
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
	return todo.Step(9)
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
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	return todo.Step(9)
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
