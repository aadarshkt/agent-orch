// Package api is the HTTP API the orch CLI and the frontend talk to.
//
// Routes use net/http's method-and-path patterns. Every route except
// /health runs behind authentication (tenancy.Authenticate); a handler gets
// the caller's Principal and returns an error, which writeError maps to a
// status code. Error bodies are {"detail": "..."} (the frontend reads that).
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/experiments"
	"github.com/aadarshkt/agent-orch/backend/internal/swarm"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

type Server struct {
	DB *pgxpool.Pool
}

// handler is a route behind authentication.
type handler func(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error

// New returns the API's root handler.
func New(pool *pgxpool.Pool) http.Handler {
	s := &Server{DB: pool}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.Handle("POST /experiments", s.authed("member", s.submitExperiment))
	mux.Handle("GET /experiments", s.authed("", s.listExperiments))
	mux.Handle("GET /experiments/{id}", s.authed("", s.getExperiment))
	mux.Handle("POST /experiments/{id}/cancel", s.authed("member", s.cancelExperiment))

	mux.Handle("GET /trials/{id}", s.authed("", s.getTrial))
	mux.Handle("GET /trials/{id}/llm-calls", s.authed("", s.listLLMCalls))
	mux.Handle("GET /trials/{id}/grades", s.authed("", s.listGrades))
	mux.Handle("GET /trials/{id}/events", s.authed("", s.streamEvents))

	mux.Handle("GET /fleet", s.authed("", s.fleet))

	mux.Handle("POST /swarms", s.authed("member", s.createSwarm))
	mux.Handle("GET /swarms", s.authed("", s.listSwarms))
	mux.Handle("GET /swarms/{id}", s.authed("", s.getSwarm))
	mux.Handle("GET /swarms/{id}/findings", s.authed("", s.listSwarmFindings))
	mux.Handle("GET /swarms/{id}/groups/{gid}", s.authed("", s.getSwarmGroup))
	mux.Handle("POST /swarms/{id}/cancel", s.authed("member", s.cancelSwarm))

	return withCORS(corsFromEnv(), recoverNotBuilt(mux))
}

// authed wraps h with authentication and, when role isn't "", a role check.
func (s *Server) authed(role string, h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := tenancy.Authenticate(r.Context(), s.DB, r.Header.Get("Authorization"))
		if err == nil && role != "" {
			err = tenancy.Authorize(p, role)
		}
		if err == nil {
			err = h(w, r.WithContext(tenancy.WithPrincipal(r.Context(), p)), p)
		}
		if err != nil {
			writeError(w, r, err)
		}
	})
}

// ── errors ───────────────────────────────────────────────────────────────

// HTTPError is an error with the status and detail the client should see.
type HTTPError struct {
	Status int
	Detail string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%d: %s", e.Status, e.Detail) }

func httpErrorf(status int, format string, args ...any) error {
	return &HTTPError{status, fmt.Sprintf(format, args...)}
}

// errNotFound is the answer for a missing row and for another tenant's row
// alike: don't confirm that someone else's resource exists.
var errNotFound = &HTTPError{http.StatusNotFound, "not found"}

const unauthorizedDetail = "missing or invalid API key"

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var httpErr *HTTPError
	var cfgErr *config.Error
	switch {
	case errors.Is(err, todo.ErrNotBuilt):
		// Scaffolded routes answer 501 with the step that builds them.
		writeJSON(w, http.StatusNotImplemented, detail(err.Error()))
	case errors.Is(err, tenancy.ErrUnauthorized):
		// One body for every auth failure, so a caller can't tell which
		// check failed.
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, detail(unauthorizedDetail))
	case errors.Is(err, tenancy.ErrForbidden):
		writeJSON(w, http.StatusForbidden, detail("your role does not allow this"))
	case errors.Is(err, tenancy.ErrQuotaExceeded):
		writeJSON(w, http.StatusTooManyRequests, detail(err.Error()))
	case errors.Is(err, swarm.ErrNotFound):
		writeJSON(w, http.StatusNotFound, detail("not found"))
	case errors.As(err, &cfgErr), errors.Is(err, experiments.ErrInvalid):
		writeJSON(w, http.StatusUnprocessableEntity, detail(err.Error()))
	case errors.As(err, &httpErr):
		writeJSON(w, httpErr.Status, detail(httpErr.Detail))
	default:
		slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		writeJSON(w, http.StatusInternalServerError, detail("internal error"))
	}
}

func detail(msg string) map[string]string { return map[string]string{"detail": msg} }

// recoverNotBuilt turns a stub's not-built panic into a 501, like a returned
// todo error.
func recoverNotBuilt(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if err := todo.FromPanic(v); err != nil {
					writeError(w, r, err)
					return
				}
				slog.Error("panic", "method", r.Method, "path", r.URL.Path, "panic", v)
				writeJSON(w, http.StatusInternalServerError, detail("internal error"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// ── helpers for handlers ─────────────────────────────────────────────────

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// maxBodyBytes bounds request bodies; an experiment with 100k inline tasks
// still fits.
const maxBodyBytes = 64 << 20

// decodeJSON reads the request body into v; malformed JSON is a 422.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(v); err != nil {
		return httpErrorf(http.StatusUnprocessableEntity, "invalid JSON body: %v", err)
	}
	return nil
}

// pathID parses the {id} path value; an id that isn't a UUID can't exist.
func pathID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return uuid.Nil, errNotFound
	}
	return id, nil
}

// ── CORS ─────────────────────────────────────────────────────────────────

type corsConfig struct {
	origins          []string
	allowCredentials bool
}

// Local dev origins, used when CORS_ORIGINS is unset.
var defaultCORSOrigins = []string{
	"http://localhost:3000",
	"http://localhost:3001",
	"http://127.0.0.1:3000",
	"http://127.0.0.1:3001",
}

// corsFromEnv reads comma-separated origins from CORS_ORIGINS. "*" allows any
// origin, but then credentials are not allowed.
func corsFromEnv() corsConfig {
	raw := strings.TrimSpace(os.Getenv("CORS_ORIGINS"))
	if raw == "" {
		return corsConfig{defaultCORSOrigins, true}
	}
	var origins []string
	for _, o := range strings.Split(raw, ",") {
		if o = strings.TrimSpace(o); o != "" {
			origins = append(origins, o)
		}
	}
	return corsConfig{origins, !slices.Contains(origins, "*")}
}

func withCORS(cfg corsConfig, next http.Handler) http.Handler {
	anyOrigin := slices.Contains(cfg.origins, "*")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := origin != "" && (anyOrigin || slices.Contains(cfg.origins, origin))
		if allowed {
			h := w.Header()
			h.Add("Vary", "Origin")
			if cfg.allowCredentials {
				h.Set("Access-Control-Allow-Origin", origin)
				h.Set("Access-Control-Allow-Credentials", "true")
			} else {
				h.Set("Access-Control-Allow-Origin", "*")
			}
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				if reqHeaders := r.Header.Get("Access-Control-Request-Headers"); reqHeaders != "" {
					h.Set("Access-Control-Allow-Headers", reqHeaders)
				}
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
