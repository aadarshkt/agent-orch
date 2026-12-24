package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
)

func withLocal(t *testing.T, base string) {
	t.Helper()
	old := Upstreams[LocalProvider]
	ConfigureLocal(base)
	t.Cleanup(func() { Upstreams[LocalProvider] = old })
}

func TestLocalProviderIsOffUntilConfigured(t *testing.T) {
	withLocal(t, "")
	up := &recordingTransport{status: 200, body: `{}`}
	access := &TrialAccess{TrialID: uuid.New()}
	h := New(staticResolver{access}, &telemetry.MemorySink{}, &http.Client{Transport: up})
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/local/v1/chat/completions", strings.NewReader(`{"model":"qwen"}`))
	req.Header.Set("Authorization", "Bearer gk_x")
	h.ServeHTTP(resp, req)
	if resp.Code != http.StatusServiceUnavailable || up.got != nil {
		t.Fatalf("status %d, forwarded %v", resp.Code, up.got != nil)
	}
}

func TestLocalProviderIsForwardedMeteredAndFree(t *testing.T) {
	withLocal(t, "http://ollama:11434/v1/")
	up := &recordingTransport{status: 200, body: `{"choices":[{"finish_reason":"stop","message":{}}],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`}
	sink := &telemetry.MemorySink{}
	budget := TrialAccess{TrialID: uuid.New()} // no tenant key: the default "local" is sent
	h := New(staticResolver{&budget}, sink, &http.Client{Transport: up})
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/local/v1/chat/completions", strings.NewReader(`{"model":"qwen3-coder:30b"}`))
	req.Header.Set("Authorization", "Bearer gk_x")
	h.ServeHTTP(resp, req)
	if resp.Code != 200 {
		t.Fatalf("status %d body %s", resp.Code, resp.Body)
	}
	if got := up.got.URL.String(); got != "http://ollama:11434/v1/chat/completions" {
		t.Fatalf("upstream URL %s", got)
	}
	if got := up.got.Header.Get("Authorization"); got != "Bearer local" {
		t.Fatalf("auth %q", got)
	}
	calls := sink.LLMCalls()
	if len(calls) != 1 || calls[0].InputTokens != 1000 || calls[0].OutputTokens != 500 {
		t.Fatalf("calls = %+v", calls)
	}
	if _, priced := LookupPrice(LocalProvider, "qwen3-coder:30b"); !calls[0].CostUSD.IsZero() || !priced {
		t.Fatalf("cost %s, or unpriced", calls[0].CostUSD)
	}
}
