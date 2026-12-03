package spec

// Milestone 5: the LLM gateway (non-streaming first). BUILD_GUIDE step 7.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/internal/gateway"
	"github.com/aadarshkt/agent-orch/backend/internal/spectest"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
)

var (
	goodKey     = "gk_1234abcd_" + strings.Repeat("g", 43)
	gwTenant    = uuid.New()
	gwTrial     = uuid.New()
	anthropicIn = map[string]any{"model": "claude-x", "max_tokens": 100.0,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
)

type spend struct {
	trial         uuid.UUID
	input, output int
}

type fakeResolver struct {
	access *gateway.TrialAccess
	mu     sync.Mutex
	spends []spend
}

func newResolver(budget decimal.NullDecimal, spent decimal.Decimal) *fakeResolver {
	return &fakeResolver{access: &gateway.TrialAccess{
		TenantID:     gwTenant,
		TrialID:      gwTrial,
		ProviderKeys: map[string]string{"anthropic": "sk-ant-REAL", "openai": "sk-REAL"},
		BudgetUSD:    budget,
		SpentUSD:     spent,
	}}
}

func (f *fakeResolver) Resolve(_ context.Context, key string) (*gateway.TrialAccess, error) {
	if key == goodKey {
		return f.access, nil
	}
	return nil, nil
}

func (f *fakeResolver) AddSpend(_ context.Context, trialID uuid.UUID, _ decimal.Decimal, in, out int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spends = append(f.spends, spend{trialID, in, out})
	return nil
}

// upstream records what the gateway sent and answers like the provider
// would.
type upstream struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   [][]byte
}

func (u *upstream) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	u.mu.Lock()
	u.requests, u.bodies = append(u.requests, r), append(u.bodies, body)
	u.mu.Unlock()

	reply := map[string]any{
		"id": "c1", "object": "chat.completion", "model": "gpt-x",
		"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": "hi"}}},
		"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 7},
	}
	if strings.HasSuffix(r.URL.Path, "/messages") {
		reply = map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-x",
			"content":     []any{map[string]any{"type": "tool_use", "id": "t1", "name": "bash", "input": map[string]any{"cmd": "ls"}}},
			"stop_reason": "tool_use",
			"usage":       map[string]any{"input_tokens": 120, "output_tokens": 30},
		}
	}
	raw, _ := json.Marshal(reply)
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(raw)),
		Request:    r,
	}, nil
}

type gw struct {
	handler  http.Handler
	upstream *upstream
	sink     *telemetry.MemorySink
	resolver *fakeResolver
}

func buildGateway(resolver *fakeResolver) *gw {
	if resolver == nil {
		resolver = newResolver(decimal.NullDecimal{}, decimal.Zero)
	}
	up := &upstream{}
	sink := &telemetry.MemorySink{}
	handler := gateway.New(resolver, sink, &http.Client{Transport: up})
	return &gw{handler, up, sink, resolver}
}

func (g *gw) post(path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp := httptest.NewRecorder()
	g.handler.ServeHTTP(resp, req)
	return resp
}

func TestUnknownKeyIs401AndNeverForwarded(t *testing.T) {
	defer spectest.Guard(t)
	g := buildGateway(nil)
	resp := g.post("/anthropic/v1/messages", anthropicIn, map[string]string{"x-api-key": "gk_nope"})
	if resp.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", resp.Code)
	}
	if len(g.upstream.requests) != 0 || len(g.sink.LLMCalls()) != 0 {
		t.Fatal("an unknown key must never reach the provider or the trace")
	}
}

func TestAnthropicCallSwapsKeyAndRecordsIt(t *testing.T) {
	defer spectest.Guard(t)
	g := buildGateway(nil)
	resp := g.post("/anthropic/v1/messages", anthropicIn,
		map[string]string{"x-api-key": goodKey, "anthropic-version": "2023-06-01"})
	if resp.Code != http.StatusOK {
		t.Fatalf("status %d: %s", resp.Code, resp.Body)
	}
	var out struct {
		Usage struct {
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(resp.Body.Bytes(), &out); out.Usage.OutputTokens != 30 {
		t.Fatalf("response body not passed through: %s", resp.Body)
	}

	if len(g.upstream.requests) != 1 {
		t.Fatalf("%d upstream requests", len(g.upstream.requests))
	}
	sent := g.upstream.requests[0]
	if sent.Header.Get("x-api-key") != "sk-ant-REAL" || sent.Header.Get("anthropic-version") != "2023-06-01" {
		t.Fatalf("upstream headers = %v", sent.Header)
	}
	for name, values := range sent.Header {
		if strings.Contains(strings.Join(values, " "), goodKey) {
			t.Fatalf("the gateway key leaked upstream in %s", name)
		}
	}
	var sentBody map[string]any
	if json.Unmarshal(g.upstream.bodies[0], &sentBody); !reflect.DeepEqual(sentBody, anthropicIn) {
		t.Fatalf("upstream body = %s", g.upstream.bodies[0])
	}

	calls := g.sink.LLMCalls()
	if len(calls) != 1 {
		t.Fatalf("%d calls recorded", len(calls))
	}
	call := calls[0]
	if call.TenantID != gwTenant || call.TrialID != gwTrial || call.Provider != "anthropic" || call.Model != "claude-x" {
		t.Fatalf("call = %+v", call)
	}
	if call.InputTokens != 120 || call.OutputTokens != 30 || call.StopReason != "tool_use" {
		t.Fatalf("usage = %d/%d, stop %q", call.InputTokens, call.OutputTokens, call.StopReason)
	}
	if len(call.ToolCalls) != 1 || call.ToolCalls[0]["name"] != "bash" {
		t.Fatalf("tool calls = %v", call.ToolCalls)
	}
	if call.Seq != 0 || call.StatusCode != 200 {
		t.Fatalf("seq %d, status %d", call.Seq, call.StatusCode)
	}
	if !reflect.DeepEqual(g.resolver.spends, []spend{{gwTrial, 120, 30}}) {
		t.Fatalf("spend = %v", g.resolver.spends)
	}
}

func TestOpenAIBearerKey(t *testing.T) {
	defer spectest.Guard(t)
	g := buildGateway(nil)
	body := map[string]any{"model": "gpt-x", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	resp := g.post("/openai/v1/chat/completions", body, map[string]string{"Authorization": "Bearer " + goodKey})
	if resp.Code != http.StatusOK {
		t.Fatalf("status %d", resp.Code)
	}
	if got := g.upstream.requests[0].Header.Get("Authorization"); got != "Bearer sk-REAL" {
		t.Fatalf("upstream Authorization = %q", got)
	}
	if call := g.sink.LLMCalls()[0]; call.InputTokens != 50 || call.OutputTokens != 7 {
		t.Fatalf("usage = %d/%d", call.InputTokens, call.OutputTokens)
	}
}

func TestSeqIncrementsPerTrial(t *testing.T) {
	defer spectest.Guard(t)
	g := buildGateway(nil)
	for range 3 {
		g.post("/anthropic/v1/messages", anthropicIn, map[string]string{"x-api-key": goodKey})
	}
	var seqs []int
	for _, c := range g.sink.LLMCalls() {
		seqs = append(seqs, c.Seq)
	}
	if !reflect.DeepEqual(seqs, []int{0, 1, 2}) {
		t.Fatalf("seqs = %v", seqs)
	}
}

func TestSpentBudgetIs402WithoutCallingUpstream(t *testing.T) {
	defer spectest.Guard(t)
	one := decimal.NewFromInt(1)
	g := buildGateway(newResolver(decimal.NewNullDecimal(one), one))
	resp := g.post("/anthropic/v1/messages", anthropicIn, map[string]string{"x-api-key": goodKey})
	if resp.Code != http.StatusPaymentRequired || len(g.upstream.requests) != 0 {
		t.Fatalf("status %d, %d upstream requests", resp.Code, len(g.upstream.requests))
	}
}

func TestUnknownModelCostsZeroNotAnError(t *testing.T) {
	defer spectest.Guard(t)
	if cost := gateway.CostUSD("anthropic", "never-heard-of-it", 1000, 1000, 0); !cost.IsZero() {
		t.Fatalf("cost = %s", cost)
	}
}
