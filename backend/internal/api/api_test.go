package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

type apiWorld struct {
	t       *testing.T
	pool    *pgxpool.Pool
	handler http.Handler
}

func newAPIWorld(t *testing.T) *apiWorld {
	t.Setenv(tenancy.PepperEnv, "test")
	pool := dbtest.Fresh(t)
	// The API runs under row-level security, as in production; the test's
	// own pool (fixtures, checks) is the owner and sees everything.
	return &apiWorld{t, pool, New(dbtest.OpenAgain(t, pool, tenancy.ConfigureRLS))}
}

func (w *apiWorld) key(slug, role string) string {
	w.t.Helper()
	ctx := context.Background()
	var tenantID uuid.UUID
	if err := w.pool.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ($1, $1) RETURNING id`, slug).Scan(&tenantID); err != nil {
		w.t.Fatal(err)
	}
	k := tenancy.GenerateKey("ak")
	if _, err := w.pool.Exec(ctx, `INSERT INTO api_keys (tenant_id, name, prefix, key_hash, role) VALUES ($1, 'k', $2, $3, $4)`,
		tenantID, k.Prefix, k.KeyHash, role); err != nil {
		w.t.Fatal(err)
	}
	return k.Plaintext
}

func (w *apiWorld) do(method, path, key string, body, out any) int {
	w.t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+key)
	resp := httptest.NewRecorder()
	w.handler.ServeHTTP(resp, req)
	if out != nil && resp.Code < 300 {
		if err := json.Unmarshal(resp.Body.Bytes(), out); err != nil {
			w.t.Fatalf("%s %s: %v (%s)", method, path, err, resp.Body)
		}
	}
	return resp.Code
}

var helloRequest = map[string]any{
	"spec": map[string]any{
		"name":     "hello",
		"runtimes": []any{map[string]any{"name": "rt", "image": "img:1"}},
		"tasks":    map[string]any{"source": "dir", "path": "./tasks"},
		"agents":   []any{map[string]any{"name": "fake", "runtime": "rt", "models": []any{"m1", "m2"}}},
		"seeds":    2,
		"sandbox":  map[string]any{"network": "none"},
		"graders":  []any{map[string]any{"type": "command", "name": "check"}},
	},
	"tasks": []any{
		map[string]any{"id": "greet", "prompt": "p", "check": []any{"true"}},
		map[string]any{"id": "greet-fail", "prompt": "p", "check": []any{"false"}},
	},
}

func TestSubmitThenMatrix(t *testing.T) {
	w := newAPIWorld(t)
	key := w.key("acme", "member")
	var created ExperimentOut
	if code := w.do("POST", "/experiments", key, helloRequest, &created); code != http.StatusCreated {
		t.Fatalf("submit: %d", code)
	}
	if created.Counts.Queued != 8 {
		t.Fatalf("counts = %+v", created.Counts)
	}

	// Finish every trial: greet passes, greet-fail fails, one infra failure.
	ctx := context.Background()
	_, err := w.pool.Exec(ctx, `UPDATE trials SET status = 'succeeded', cost_usd = 0.5 WHERE experiment_id = $1`, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.pool.Exec(ctx, `INSERT INTO grades (tenant_id, trial_id, grader, passed, score)
		SELECT t.tenant_id, t.id, 'check', k.external_id = 'greet', 1 FROM trials t JOIN tasks k ON k.id = t.task_id
		WHERE t.experiment_id = $1`, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.pool.Exec(ctx, `UPDATE trials SET status = 'failed', failure_kind = 'infra'
		WHERE id = (SELECT id FROM trials WHERE experiment_id = $1 AND model = 'm2' ORDER BY queued_at LIMIT 1)`, created.ID)
	if err != nil {
		t.Fatal(err)
	}

	var detail ExperimentDetail
	if code := w.do("GET", "/experiments/"+created.ID.String(), key, nil, &detail); code != http.StatusOK {
		t.Fatalf("get: %d", code)
	}
	if len(detail.Matrix) != 4 {
		t.Fatalf("%d cells", len(detail.Matrix))
	}
	byKey := map[string]MatrixCell{}
	for _, c := range detail.Matrix {
		byKey[c.Task+"/"+c.Model] = c
	}
	if c := byKey["greet/m1"]; c.Trials != 2 || c.Passed != 2 || len(c.TrialIDs) != 2 || c.MeanCostUSD != 0.5 {
		t.Fatalf("greet/m1 = %+v", c)
	}
	if c := byKey["greet-fail/m1"]; c.Passed != 0 {
		t.Fatalf("greet-fail/m1 = %+v", c)
	}
	if c := byKey["greet/m2"]; c.InfraFailed != 1 {
		t.Fatalf("greet/m2 = %+v", c)
	}

	// Trials and grades: the owner sees them, another tenant gets 404.
	trialID := detail.Matrix[0].TrialIDs[0]
	var trial TrialOut
	if code := w.do("GET", "/trials/"+trialID.String(), key, nil, &trial); code != http.StatusOK || trial.ID != trialID {
		t.Fatalf("get trial: %d", code)
	}
	var grades []GradeOut
	if code := w.do("GET", "/trials/"+trialID.String()+"/grades", key, nil, &grades); code != http.StatusOK || len(grades) != 1 {
		t.Fatalf("grades: %d, %d", code, len(grades))
	}
	other := w.key("other", "member")
	for _, path := range []string{"/trials/" + trialID.String(), "/trials/" + trialID.String() + "/grades", "/experiments/" + created.ID.String()} {
		if code := w.do("GET", path, other, nil, nil); code != http.StatusNotFound {
			t.Fatalf("%s for another tenant: %d", path, code)
		}
	}
}

func TestSubmitValidationIs422(t *testing.T) {
	w := newAPIWorld(t)
	key := w.key("acme", "member")
	bad := map[string]any{"spec": map[string]any{"name": "x", "budjet": 1}, "tasks": []any{}}
	if code := w.do("POST", "/experiments", key, bad, nil); code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown field: %d", code)
	}
	noRuntime := map[string]any{"spec": map[string]any{
		"name": "x", "tasks": map[string]any{"source": "dir", "path": "t"},
		"agents": []any{map[string]any{"name": "a", "runtime": "missing", "models": []any{"m"}}},
	}, "tasks": []any{map[string]any{"id": "t", "prompt": "p"}}}
	if code := w.do("POST", "/experiments", key, noRuntime, nil); code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown runtime: %d", code)
	}
}

func TestCancelExperiment(t *testing.T) {
	w := newAPIWorld(t)
	key := w.key("acme", "member")
	var created ExperimentOut
	w.do("POST", "/experiments", key, helloRequest, &created)
	ctx := context.Background()
	// One trial is running: it gets cancel_requested, the rest are cancelled now.
	if _, err := w.pool.Exec(ctx, `UPDATE trials SET status = 'running', lease_owner = 'r1'
		WHERE id = (SELECT id FROM trials WHERE experiment_id = $1 LIMIT 1)`, created.ID); err != nil {
		t.Fatal(err)
	}
	if code := w.do("POST", "/experiments/"+created.ID.String()+"/cancel", w.key("other", "member"), nil, nil); code != http.StatusNotFound {
		t.Fatalf("another tenant cancelling: %d", code)
	}
	var out ExperimentOut
	if code := w.do("POST", "/experiments/"+created.ID.String()+"/cancel", key, nil, &out); code != http.StatusAccepted {
		t.Fatalf("cancel: %d", code)
	}
	if out.Status != "cancelled" || out.Counts.Cancelled != 7 || out.Counts.Running != 1 {
		t.Fatalf("after cancel: %+v", out)
	}
	var flagged int
	_ = w.pool.QueryRow(ctx, `SELECT count(*) FROM trials WHERE cancel_requested`).Scan(&flagged)
	if flagged != 1 {
		t.Fatalf("%d trials flagged", flagged)
	}
}

func TestFleet(t *testing.T) {
	w := newAPIWorld(t)
	key := w.key("acme", "viewer")
	ctx := context.Background()
	_, err := w.pool.Exec(ctx, `INSERT INTO runners (id, host, capacity, running, last_heartbeat_at) VALUES
		('alive', 'h1', 20, 3, now()), ('stale', 'h2', 20, 0, now() - interval '5 minutes')`)
	if err != nil {
		t.Fatal(err)
	}
	var out FleetOut
	if code := w.do("GET", "/fleet", key, nil, &out); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if len(out.Runners) != 2 || !out.Runners[0].Healthy || out.Runners[1].Healthy {
		t.Fatalf("runners = %+v", out.Runners)
	}
}
