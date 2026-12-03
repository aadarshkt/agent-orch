package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/experiments"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// listLimit bounds GET /experiments; pagination can come when someone has
// more than this many.
const listLimit = 200

// POST /experiments -> 201 ExperimentOut. Decode a SubmitExperimentRequest,
// validate it (a config.Error becomes a 422 with the loader's messages),
// then experiments.Submit in one transaction (pgx.BeginFunc).
func (s *Server) submitExperiment(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	var req SubmitExperimentRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.Spec == nil {
		return httpErrorf(http.StatusUnprocessableEntity, "spec: field required")
	}
	spec, err := config.ParseExperiment(req.Spec, "spec")
	if err != nil {
		return err
	}
	tasks := make([]config.TaskSpec, 0, len(req.Tasks))
	for i, raw := range req.Tasks {
		task, err := config.ParseTask(raw, fmt.Sprintf("tasks[%d]", i))
		if err != nil {
			return err
		}
		tasks = append(tasks, task)
	}

	var exp db.Experiment
	err = pgx.BeginFunc(r.Context(), s.DB, func(tx pgx.Tx) error {
		var err error
		exp, err = experiments.Submit(r.Context(), tx, p, spec, tasks)
		return err
	})
	if err != nil {
		return err
	}
	out, err := s.experimentOuts(r.Context(), []db.Experiment{exp})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, out[0])
	return nil
}

// GET /experiments -> []ExperimentOut, newest first, with status counts.
// One grouped query, not one per row.
func (s *Server) listExperiments(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	rows, err := s.DB.Query(r.Context(), `SELECT * FROM experiments WHERE tenant_id = $1
		ORDER BY created_at DESC, id LIMIT $2`, p.TenantID, listLimit)
	if err != nil {
		return err
	}
	exps, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.Experiment])
	if err != nil {
		return err
	}
	out, err := s.experimentOuts(r.Context(), exps)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// GET /experiments/{id} -> ExperimentDetail. 404 (not 403) for another
// tenant's experiment: don't confirm it exists.
func (s *Server) getExperiment(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	exp, err := s.experimentFor(r.Context(), p, r)
	if err != nil {
		return err
	}
	outs, err := s.experimentOuts(r.Context(), []db.Experiment{exp})
	if err != nil {
		return err
	}
	detail := ExperimentDetail{ExperimentOut: outs[0], Spec: map[string]any{}, Matrix: []MatrixCell{}}
	if len(exp.Spec) > 0 {
		if err := json.Unmarshal(exp.Spec, &detail.Spec); err != nil {
			return fmt.Errorf("experiment %s spec: %w", exp.ID, err)
		}
	}
	detail.Matrix, err = s.matrix(r.Context(), p.TenantID, exp.ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, detail)
	return nil
}

// POST /experiments/{id}/cancel -> 202. See experiments.Cancel.
func (s *Server) cancelExperiment(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	err = pgx.BeginFunc(r.Context(), s.DB, func(tx pgx.Tx) error {
		return experiments.Cancel(r.Context(), tx, p, id)
	})
	if errors.Is(err, experiments.ErrNotFound) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	exp, err := s.experimentFor(r.Context(), p, r)
	if err != nil {
		return err
	}
	outs, err := s.experimentOuts(r.Context(), []db.Experiment{exp})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, outs[0])
	return nil
}

// experimentFor loads the {id} experiment if it is the caller's tenant's.
func (s *Server) experimentFor(ctx context.Context, p tenancy.Principal, r *http.Request) (db.Experiment, error) {
	id, err := pathID(r)
	if err != nil {
		return db.Experiment{}, err
	}
	rows, err := s.DB.Query(ctx, `SELECT * FROM experiments WHERE id = $1 AND tenant_id = $2`, id, p.TenantID)
	if err != nil {
		return db.Experiment{}, err
	}
	exp, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Experiment])
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Experiment{}, errNotFound
	}
	return exp, err
}

// experimentOuts adds status counts and cost to experiments, with one
// grouped query for all of them.
func (s *Server) experimentOuts(ctx context.Context, exps []db.Experiment) ([]ExperimentOut, error) {
	out := make([]ExperimentOut, len(exps))
	if len(exps) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(exps))
	index := make(map[uuid.UUID]int, len(exps))
	for i, e := range exps {
		ids[i], index[e.ID] = e.ID, i
		out[i] = ExperimentOut{ID: e.ID, Name: e.Name, Status: e.Status, CreatedAt: e.CreatedAt, FinishedAt: e.FinishedAt}
	}
	// Every experiment here is the caller's tenant's (the callers filter
	// on it), so its trials are too.
	rows, err := s.DB.Query(ctx, `SELECT experiment_id, status, count(*), coalesce(sum(cost_usd), 0)::float8
		FROM trials WHERE experiment_id = ANY($1) GROUP BY experiment_id, status`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var status string
		var n int
		var cost float64
		if err := rows.Scan(&id, &status, &n, &cost); err != nil {
			return nil, err
		}
		e := &out[index[id]]
		e.Counts.add(status, n)
		e.CostUSD += cost
	}
	return out, rows.Err()
}

func (c *StatusCounts) add(status string, n int) {
	switch status {
	case "queued":
		c.Queued += n
	case "leased":
		c.Leased += n
	case "running":
		c.Running += n
	case "succeeded":
		c.Succeeded += n
	case "failed":
		c.Failed += n
	case "cancelled":
		c.Cancelled += n
	}
}

// matrix is one cell per (task, agent, model), aggregated over seeds, in
// one grouped query. A trial passes when it has at least one grade and
// every grade passed; an ungradable grade (passed NULL) doesn't pass.
func (s *Server) matrix(ctx context.Context, tenantID, experimentID uuid.UUID) ([]MatrixCell, error) {
	rows, err := s.DB.Query(ctx, `
		WITH per_trial AS (
			SELECT t.id, k.external_id AS task, t.agent_name, t.model, t.failure_kind, t.cost_usd,
				count(g.id) > 0 AND bool_and(coalesce(g.passed, false)) AS passed
			FROM trials t
			JOIN tasks k ON k.id = t.task_id
			LEFT JOIN grades g ON g.trial_id = t.id
			WHERE t.experiment_id = $1 AND t.tenant_id = $2
			GROUP BY t.id, k.external_id
		)
		SELECT task, agent_name, model, count(*),
			count(*) FILTER (WHERE passed),
			count(*) FILTER (WHERE failure_kind = 'infra'),
			coalesce(avg(cost_usd), 0)::float8,
			array_agg(id ORDER BY id)
		FROM per_trial
		GROUP BY task, agent_name, model
		ORDER BY task, agent_name, model`, experimentID, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cells := []MatrixCell{}
	for rows.Next() {
		var c MatrixCell
		if err := rows.Scan(&c.Task, &c.Agent, &c.Model, &c.Trials, &c.Passed, &c.InfraFailed, &c.MeanCostUSD, &c.TrialIDs); err != nil {
			return nil, err
		}
		cells = append(cells, c)
	}
	return cells, rows.Err()
}
