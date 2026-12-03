package api

import (
	"net/http"

	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// POST /experiments -> 201 ExperimentOut. Decode a SubmitExperimentRequest,
// validate it (a config.Error becomes a 422 with the loader's messages),
// then experiments.Submit in one transaction (pgx.BeginFunc).
func (s *Server) submitExperiment(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	return todo.Step(2)
}

// GET /experiments -> []ExperimentOut, newest first, with status counts.
// One grouped query, not one per row.
func (s *Server) listExperiments(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	return todo.Step(2)
}

// GET /experiments/{id} -> ExperimentDetail. 404 (not 403) for another
// tenant's experiment: don't confirm it exists. The matrix comes in step 6.
func (s *Server) getExperiment(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	return todo.Step(2)
}

// POST /experiments/{id}/cancel -> 202. See experiments.Cancel.
func (s *Server) cancelExperiment(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	return todo.Step(11)
}
