package api

import (
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/swarm"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// Swarm routes. See internal/swarm for what a swarm is; the controller that
// advances them runs next to this API (cmd/api).

// CreateSwarmRequest carries a swarm spec as JSON, or as the YAML text of a
// swarm file (what the web UI's editor sends). Exactly one is required.
type CreateSwarmRequest struct {
	Spec map[string]any `json:"spec"`
	YAML string         `json:"yaml"`
}

// POST /swarms -> 201 swarm.Detail. The swarm and its discovery experiment
// are created in one transaction.
func (s *Server) createSwarm(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	var req CreateSwarmRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return err
	}
	var data any = req.Spec
	switch {
	case req.Spec != nil && req.YAML != "":
		return httpErrorf(http.StatusUnprocessableEntity, "send spec or yaml, not both")
	case req.YAML != "":
		var parsed any
		if err := yaml.Unmarshal([]byte(req.YAML), &parsed); err != nil {
			return httpErrorf(http.StatusUnprocessableEntity, "yaml: %v", err)
		}
		data = parsed
	case req.Spec == nil:
		return httpErrorf(http.StatusUnprocessableEntity, "spec: field required")
	}
	spec, err := config.ParseSwarm(data, "swarm")
	if err != nil {
		return err
	}
	var id uuid.UUID
	err = pgx.BeginFunc(r.Context(), s.DB, func(tx pgx.Tx) error {
		sw, err := swarm.Create(r.Context(), tx, p, spec)
		id = sw.ID
		return err
	})
	if err != nil {
		return err
	}
	d, err := swarm.Get(r.Context(), s.DB, p.TenantID, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, d)
	return nil
}

// GET /swarms -> []swarm.Summary, newest first.
func (s *Server) listSwarms(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	out, err := swarm.List(r.Context(), s.DB, p.TenantID, listLimit)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// GET /swarms/{id} -> swarm.Detail: phases, groups and the report's
// headline numbers.
func (s *Server) getSwarm(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	d, err := swarm.Get(r.Context(), s.DB, p.TenantID, id)
	if errors.Is(err, swarm.ErrNotFound) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

// GET /swarms/{id}/findings -> []swarm.FindingOut, every finding reported.
func (s *Server) listSwarmFindings(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if _, err := swarm.Get(r.Context(), s.DB, p.TenantID, id); errors.Is(err, swarm.ErrNotFound) {
		return errNotFound
	} else if err != nil {
		return err
	}
	out, err := swarm.Findings(r.Context(), s.DB, p.TenantID, id, nil)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// GET /swarms/{id}/groups/{gid} -> swarm.GroupDetail, with the PoC files.
func (s *Server) getSwarmGroup(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	gid, err := uuid.Parse(r.PathValue("gid"))
	if err != nil {
		return errNotFound
	}
	d, err := swarm.GetGroup(r.Context(), s.DB, p.TenantID, id, gid)
	if errors.Is(err, swarm.ErrNotFound) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

// POST /swarms/{id}/cancel -> 202 swarm.Detail.
func (s *Server) cancelSwarm(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	err = pgx.BeginFunc(r.Context(), s.DB, func(tx pgx.Tx) error {
		return swarm.Cancel(r.Context(), tx, p, id)
	})
	if errors.Is(err, swarm.ErrNotFound) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	d, err := swarm.Get(r.Context(), s.DB, p.TenantID, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, d)
	return nil
}
