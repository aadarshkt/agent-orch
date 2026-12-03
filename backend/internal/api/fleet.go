package api

import (
	"net/http"

	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// GET /fleet -> FleetOut: runners (healthy = heartbeat within 3 intervals)
// and the caller's tenant-wide trial counts. Runners are shared
// infrastructure: show capacity, never other tenants' trial details.
func (s *Server) fleet(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	return todo.Step(12)
}
