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
	"github.com/aadarshkt/agent-orch/backend/internal/hunt"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// POST /hunts -> 201 HuntOut. The hunt and its hunt experiment are stored
// in one transaction; the reconciler takes it from there.
func (s *Server) submitHunt(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	var req SubmitHuntRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.Spec == nil {
		return httpErrorf(http.StatusUnprocessableEntity, "spec: field required")
	}
	spec, err := config.ParseHunt(req.Spec, "spec")
	if err != nil {
		return err
	}
	var h db.Hunt
	err = pgx.BeginFunc(r.Context(), s.DB, func(tx pgx.Tx) error {
		var err error
		h, err = hunt.Submit(r.Context(), tx, p, spec)
		return err
	})
	if err != nil {
		return err
	}
	out, err := s.huntOuts(r.Context(), []db.Hunt{h})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, out[0])
	return nil
}

// GET /hunts -> []HuntOut, newest first.
func (s *Server) listHunts(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	rows, err := s.DB.Query(r.Context(), `SELECT * FROM hunts WHERE tenant_id = $1
		ORDER BY created_at DESC, id LIMIT $2`, p.TenantID, listLimit)
	if err != nil {
		return err
	}
	hunts, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.Hunt])
	if err != nil {
		return err
	}
	out, err := s.huntOuts(r.Context(), hunts)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// GET /hunts/{id} -> HuntDetail: the hunt, its experiments' counts, its
// issues in verification order, and the report once it is done.
func (s *Server) getHunt(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	h, err := s.huntFor(r.Context(), p, r)
	if err != nil {
		return err
	}
	outs, err := s.huntOuts(r.Context(), []db.Hunt{h})
	if err != nil {
		return err
	}
	detail := HuntDetail{HuntOut: outs[0], Spec: map[string]any{}, Issues: []IssueOut{}, Report: h.Report}
	if err := json.Unmarshal(h.Spec, &detail.Spec); err != nil {
		return fmt.Errorf("hunt %s spec: %w", h.ID, err)
	}
	rows, err := s.DB.Query(r.Context(), `SELECT * FROM issues WHERE hunt_id = $1 AND tenant_id = $2 ORDER BY ordinal`,
		h.ID, p.TenantID)
	if err != nil {
		return err
	}
	issues, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.Issue])
	if err != nil {
		return err
	}
	for _, i := range issues {
		var rep hunt.Finding
		_ = json.Unmarshal(i.Representative, &rep)
		detail.Issues = append(detail.Issues, IssueOut{
			ID: i.ID, Ordinal: i.Ordinal, Family: i.Family, File: i.File, StartLine: i.StartLine, EndLine: i.EndLine,
			Function: i.Function, Severity: i.Severity, Title: rep.Title, FindingCount: i.FindingCount,
			HunterCount: i.HunterCount, Status: i.Status, Verdict: i.Verdict, VerifyTrialID: i.VerifyTrialID,
			BenchmarkMatch: i.BenchmarkMatch,
		})
	}
	writeJSON(w, http.StatusOK, detail)
	return nil
}

// POST /hunts/{id}/cancel -> 202 HuntOut.
func (s *Server) cancelHunt(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	err = pgx.BeginFunc(r.Context(), s.DB, func(tx pgx.Tx) error {
		return hunt.Cancel(r.Context(), tx, p, id)
	})
	if errors.Is(err, hunt.ErrNotFound) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	h, err := s.huntFor(r.Context(), p, r)
	if err != nil {
		return err
	}
	outs, err := s.huntOuts(r.Context(), []db.Hunt{h})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, outs[0])
	return nil
}

func (s *Server) huntFor(ctx context.Context, p tenancy.Principal, r *http.Request) (db.Hunt, error) {
	id, err := pathID(r)
	if err != nil {
		return db.Hunt{}, err
	}
	rows, err := s.DB.Query(ctx, `SELECT * FROM hunts WHERE id = $1 AND tenant_id = $2`, id, p.TenantID)
	if err != nil {
		return db.Hunt{}, err
	}
	h, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Hunt])
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Hunt{}, errNotFound
	}
	return h, err
}

// huntOuts adds each hunt's experiments, with their counts and cost.
func (s *Server) huntOuts(ctx context.Context, hunts []db.Hunt) ([]HuntOut, error) {
	var ids []uuid.UUID
	for _, h := range hunts {
		for _, id := range []*uuid.UUID{h.HuntExperimentID, h.VerifyExperimentID} {
			if id != nil {
				ids = append(ids, *id)
			}
		}
	}
	byID := map[uuid.UUID]*ExperimentOut{}
	if len(ids) > 0 {
		rows, err := s.DB.Query(ctx, `SELECT * FROM experiments WHERE id = ANY($1)`, ids)
		if err != nil {
			return nil, err
		}
		exps, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.Experiment])
		if err != nil {
			return nil, err
		}
		outs, err := s.experimentOuts(ctx, exps)
		if err != nil {
			return nil, err
		}
		for i := range outs {
			byID[outs[i].ID] = &outs[i]
		}
	}
	out := make([]HuntOut, len(hunts))
	for i, h := range hunts {
		out[i] = HuntOut{ID: h.ID, Name: h.Name, Phase: h.Phase, Error: h.Error, CreatedAt: h.CreatedAt, FinishedAt: h.FinishedAt}
		if h.HuntExperimentID != nil {
			out[i].Hunt = byID[*h.HuntExperimentID]
		}
		if h.VerifyExperimentID != nil {
			out[i].Verify = byID[*h.VerifyExperimentID]
		}
	}
	return out, nil
}
