package api

import (
	"net/http"

	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// GET /trials/{id} -> TrialOut, tenant-scoped (404 otherwise).
func (s *Server) getTrial(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	return todo.Step(6)
}

// GET /trials/{id}/llm-calls -> []LLMCallOut in seq order: the agent's
// trajectory as the model saw it.
func (s *Server) listLLMCalls(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	return todo.Step(9)
}

// GET /trials/{id}/grades -> []GradeOut.
func (s *Server) listGrades(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	return todo.Step(6)
}

// GET /trials/{id}/events, as Server-Sent Events: replay trial_events after
// `last_event_id` (query) or the Last-Event-ID header, then tail until the
// trial finishes.
//
// Write `id: <seq>\ndata: <json>\n\n` per event and call
// w.(http.Flusher).Flush() after each; stop when r.Context() is done (the
// client went away). The old Python route at commit 83eaec1
// (backend/src/api/routes/events.py) has a working replay-then-tail loop to
// adapt: trial ids, tenant checks.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	return todo.Step(9)
}
