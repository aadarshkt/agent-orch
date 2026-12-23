package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/internal/db/dbtest"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

func TestCostWithCache(t *testing.T) {
	// Opus 5.5: $4 in, $20 out, $0.20 cache read, $5 cache write per MTok.
	got := Cost("anthropic", "claude-opus-5-5", Usage{Input: 1_000_000, Output: 100_000, CacheRead: 2_000_000, CacheWrite: 1_000_000})
	want := decimal.RequireFromString("4").Add(decimal.RequireFromString("2")).Add(decimal.RequireFromString("0.4")).Add(decimal.RequireFromString("5"))
	if !got.Equal(want) {
		t.Fatalf("cost = %s, want %s", got, want)
	}
}

func TestOpenRouterFallsBackToTheVendorPrice(t *testing.T) {
	if _, ok := LookupPrice("openrouter", "anthropic/claude-sonnet-5.5"); !ok {
		t.Fatal("an OpenRouter Claude id must find the first-party price")
	}
}

func TestPricingFileMustParse(t *testing.T) {
	if _, err := ParsePrices([]byte("anthropic: {m: {input: -1, output: 1}}")); err == nil {
		t.Fatal("a negative price must be refused")
	}
}

type staticResolver struct{ access *TrialAccess }

func (s staticResolver) Resolve(context.Context, string) (*TrialAccess, error) { return s.access, nil }
func (s staticResolver) AddSpend(context.Context, uuid.UUID, decimal.Decimal, int, int) error {
	return nil
}

type recordingTransport struct {
	status int
	body   string
	got    *http.Request
}

func (rt *recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rt.got = r
	return &http.Response{StatusCode: rt.status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(rt.body)), Request: r}, nil
}

func TestTheGatewayKeyNeverLeavesInAnyHeader(t *testing.T) {
	key := "gk_1234abcd_" + strings.Repeat("k", 43)
	up := &recordingTransport{status: 200, body: `{"usage":{"input_tokens":1,"output_tokens":1}}`}
	access := &TrialAccess{TrialID: uuid.New(), ProviderKeys: map[string]string{"anthropic": "sk-real"}}
	h := New(staticResolver{access}, &telemetry.MemorySink{}, &http.Client{Transport: up})
	req := httptest.NewRequest("POST", "/anthropic/v1/messages", strings.NewReader(`{"model":"m"}`))
	req.Header.Set("x-api-key", key)
	req.Header.Set("X-Debug-Echo", "key="+key)
	req.Header.Set("Cookie", "session=1")
	h.ServeHTTP(httptest.NewRecorder(), req)
	for name, values := range up.got.Header {
		if strings.Contains(strings.Join(values, ","), key) || name == "Cookie" {
			t.Fatalf("leaked upstream in %s", name)
		}
	}
}

func TestUpstreamErrorsPassThroughAndAreRecorded(t *testing.T) {
	up := &recordingTransport{status: 429, body: `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`}
	sink := &telemetry.MemorySink{}
	access := &TrialAccess{TrialID: uuid.New(), ProviderKeys: map[string]string{"anthropic": "sk-real"}}
	h := New(staticResolver{access}, sink, &http.Client{Transport: up})
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/anthropic/v1/messages", strings.NewReader(`{"model":"m"}`))
	req.Header.Set("x-api-key", "gk_x")
	h.ServeHTTP(resp, req)
	if resp.Code != 429 || !strings.Contains(resp.Body.String(), "slow down") {
		t.Fatalf("status %d body %s", resp.Code, resp.Body)
	}
	calls := sink.LLMCalls()
	if len(calls) != 1 || calls[0].StatusCode != 429 || !strings.Contains(calls[0].Error, "429") {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestMissingProviderKeyIsNotForwarded(t *testing.T) {
	up := &recordingTransport{status: 200, body: `{}`}
	access := &TrialAccess{TrialID: uuid.New(), ProviderKeys: map[string]string{}}
	h := New(staticResolver{access}, &telemetry.MemorySink{}, &http.Client{Transport: up})
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/openai/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
	req.Header.Set("Authorization", "Bearer gk_x")
	h.ServeHTTP(resp, req)
	if resp.Code != http.StatusForbidden || up.got != nil {
		t.Fatalf("status %d, forwarded %v", resp.Code, up.got != nil)
	}
}

func TestDBResolver(t *testing.T) {
	t.Setenv(tenancy.PepperEnv, "test")
	pool := dbtest.Fresh(t)
	ctx := context.Background()
	var tenantID, taskSetID, taskID, expID, trialID uuid.UUID
	scan := func(dest *uuid.UUID, sql string, args ...any) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	scan(&tenantID, `INSERT INTO tenants (slug, name) VALUES ('a', 'a') RETURNING id`)
	scan(&taskSetID, `INSERT INTO task_sets (tenant_id, name, version) VALUES ($1, 'ts', 'v') RETURNING id`, tenantID)
	scan(&taskID, `INSERT INTO tasks (tenant_id, task_set_id, external_id, spec, spec_hash) VALUES ($1, $2, 't', '{}', 'h') RETURNING id`, tenantID, taskSetID)
	scan(&expID, `INSERT INTO experiments (tenant_id, name, spec, spec_hash, task_set_id) VALUES ($1, 'e', '{}', 'h', $2) RETURNING id`, tenantID, taskSetID)
	scan(&trialID, `INSERT INTO trials (tenant_id, experiment_id, task_id, agent_name, runtime_name, model, fingerprint, plan, status)
		VALUES ($1, $2, $3, 'a', 'r', 'm', 'f', '{}', 'running') RETURNING id`, tenantID, expID, taskID)
	key := tenancy.GenerateKey("gk")
	if _, err := pool.Exec(ctx, `INSERT INTO gateway_keys (tenant_id, trial_id, prefix, key_hash, budget_usd, expires_at)
		VALUES ($1, $2, $3, $4, 1.5, $5)`, tenantID, trialID, key.Prefix, key.KeyHash, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	r := &DBResolver{DB: pool, ProviderKeys: func(context.Context, uuid.UUID) (map[string]string, error) {
		return map[string]string{"anthropic": "sk"}, nil
	}}

	access, err := r.Resolve(ctx, key.Plaintext)
	if err != nil || access == nil || access.TrialID != trialID || !access.BudgetUSD.Decimal.Equal(decimal.RequireFromString("1.5")) {
		t.Fatalf("resolve = %+v, %v", access, err)
	}
	wrong := key.Plaintext[:len(key.Plaintext)-1] + "Z"
	if a, _ := r.Resolve(ctx, wrong); a != nil {
		t.Fatal("a wrong secret must not resolve")
	}
	for i := range 2 {
		if seq, err := r.NextSeq(ctx, trialID); err != nil || seq != i {
			t.Fatalf("seq %d, %v", seq, err)
		}
	}
	if err := r.AddSpend(ctx, trialID, decimal.RequireFromString("0.25"), 100, 10); err != nil {
		t.Fatal(err)
	}
	if access, _ = r.Resolve(ctx, key.Plaintext); !access.SpentUSD.Equal(decimal.RequireFromString("0.25")) {
		t.Fatalf("spent = %s", access.SpentUSD)
	}
	if _, err := pool.Exec(ctx, `UPDATE trials SET status = 'succeeded' WHERE id = $1`, trialID); err != nil {
		t.Fatal(err)
	}
	if a, _ := r.Resolve(ctx, key.Plaintext); a != nil {
		t.Fatal("a key must die with its trial")
	}
}

func TestTenantProviderKeysAndTheDevFallback(t *testing.T) {
	pool := dbtest.Fresh(t)
	ctx := context.Background()
	box, _ := tenancy.NewSecretBox(make([]byte, 32))
	var a, b uuid.UUID
	_ = pool.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ('a', 'a') RETURNING id`).Scan(&a)
	_ = pool.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ('b', 'b') RETURNING id`).Scan(&b)
	if err := tenancy.PutSecret(ctx, pool, box, a, "ANTHROPIC_API_KEY", "sk-ant-a"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "sk-or-env")

	keys, err := TenantProviderKeys(pool, box, false)(ctx, a)
	if err != nil || keys["anthropic"] != "sk-ant-a" || keys["openrouter"] != "" {
		t.Fatalf("a without fallback: %v %v", keys, err)
	}
	if keys, _ := TenantProviderKeys(pool, box, false)(ctx, b); keys["anthropic"] != "" {
		t.Fatal("tenant b must never get tenant a's key")
	}
	if keys, _ := TenantProviderKeys(pool, box, true)(ctx, b); keys["openrouter"] != "sk-or-env" || keys["anthropic"] != "" {
		t.Fatalf("b with fallback: %v", keys)
	}
}

func TestDeepSeekCostsDoubleAtPeak(t *testing.T) {
	u := Usage{Input: 1_000_000, Output: 1_000_000, CacheRead: 1_000_000}
	off := CostAt("commandcode", "deepseek/deepseek-v4.1-flash", u, time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC))
	peak := CostAt("commandcode", "deepseek/deepseek-v4.1-flash", u, time.Date(2026, 12, 22, 7, 0, 0, 0, time.UTC))
	if off.String() != "0.753" || peak.String() != "1.506" {
		t.Fatalf("off-peak %s, peak %s; want 0.753 and 1.506", off, peak)
	}
}
