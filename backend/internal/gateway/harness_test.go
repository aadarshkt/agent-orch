package gateway

// The opencode (OpenCode Zen) and Command Code routes. The wire formats here
// are what the opencode 1.19 and Command Code 1.96 CLIs sent and accepted
// when run against a stub server.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
)

// capture records the upstream request (with its body) and answers with
// body, streamed through a pipe so it is relayed as it would be live.
type capture struct {
	contentType string
	body        string
	status      int
	got         *http.Request
	sent        []byte
}

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.got = r
	if r.Body != nil {
		c.sent, _ = io.ReadAll(r.Body)
	}
	status := c.status
	if status == 0 {
		status = 200
	}
	pr, pw := io.Pipe()
	go func() {
		// Split mid-line, as a network would.
		for i := 0; i < len(c.body); i += 29 {
			_, _ = io.WriteString(pw, c.body[i:min(i+29, len(c.body))])
		}
		pw.Close()
	}()
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {c.contentType}}, Body: pr, Request: r}, nil
}

func harnessGateway(up http.RoundTripper, keys map[string]string) (http.Handler, *telemetry.MemorySink) {
	sink := &telemetry.MemorySink{}
	access := &TrialAccess{TrialID: uuid.New(), ProviderKeys: keys}
	return New(staticResolver{access}, sink, &http.Client{Transport: up}), sink
}

func post(h http.Handler, path, body string) *httptest.ResponseRecorder {
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer gk_x")
	h.ServeHTTP(resp, req)
	return resp
}

func TestOpenCodeFreeModelsUseThePublicKey(t *testing.T) {
	up := &capture{contentType: "text/event-stream", body: "" +
		`data: {"model":"big-pickle","choices":[{"delta":{"content":"hi"}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		`data: {"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":3}}` + "\n\n" +
		"data: [DONE]\n\n"}
	h, sink := harnessGateway(up, map[string]string{}) // the tenant has no Zen key
	resp := post(h, "/opencode/inference/openai/v1/chat/completions", `{"model":"big-pickle","stream":true}`)
	if resp.Code != 200 || resp.Body.String() != up.body {
		t.Fatalf("status %d body %q", resp.Code, resp.Body)
	}
	if got := up.got.URL.String(); got != "https://opencode.ai/inference/openai/v1/chat/completions" {
		t.Fatalf("upstream %s", got)
	}
	if got := up.got.Header.Get("Authorization"); got != "Bearer public" {
		t.Fatalf("auth %q", got)
	}
	var sent map[string]any
	_ = json.Unmarshal(up.sent, &sent)
	if opts, _ := sent["stream_options"].(map[string]any); opts["include_usage"] != true {
		t.Fatalf("chat completions should ask for usage: %s", up.sent)
	}
	c := sink.LLMCalls()[0]
	if c.Provider != "opencode" || c.Model != "big-pickle" || c.InputTokens != 11 || c.OutputTokens != 3 ||
		!c.CostUSD.IsZero() || c.Error != "" {
		t.Fatalf("call %+v", c)
	}
}

func TestOpenCodeTenantKeyWins(t *testing.T) {
	up := &capture{contentType: "application/json", body: `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`}
	h, _ := harnessGateway(up, map[string]string{"opencode": "zen-real"})
	post(h, "/opencode/zen/v1/chat/completions", `{"model":"kimi-k3"}`)
	if up.got.URL.Path != "/zen/v1/chat/completions" || up.got.Header.Get("Authorization") != "Bearer zen-real" {
		t.Fatalf("upstream %s auth %q", up.got.URL, up.got.Header.Get("Authorization"))
	}
}

func TestOpenCodeResponsesStream(t *testing.T) {
	up := &capture{contentType: "text/event-stream", body: "" +
		"event: response.created\n" + `data: {"type":"response.created","response":{"model":"muse-ember-1.1-free"}}` + "\n\n" +
		"event: response.output_item.done\n" + `data: {"type":"response.output_item.done","item":{"type":"function_call","name":"bash","arguments":"{\"command\":\"ls\"}"}}` + "\n\n" +
		"event: response.completed\n" + `data: {"type":"response.completed","response":{"model":"muse-ember-1.1-free","status":"completed","usage":{"input_tokens":120,"output_tokens":9,"input_tokens_details":{"cached_tokens":100}}}}` + "\n\n"}
	h, sink := harnessGateway(up, map[string]string{})
	post(h, "/opencode/inference/openai/v1/responses", `{"model":"muse-ember-1.1-free","stream":true,"input":[]}`)
	if strings.Contains(string(up.sent), "stream_options") {
		t.Fatalf("the Responses API takes no stream_options.include_usage: %s", up.sent)
	}
	c := sink.LLMCalls()[0]
	if c.InputTokens != 120 || c.OutputTokens != 9 || c.StopReason != "completed" || !c.CostUSD.IsZero() || c.Error != "" {
		t.Fatalf("call %+v", c)
	}
	if len(c.ToolCalls) != 1 || c.ToolCalls[0]["name"] != "bash" || c.ToolCalls[0]["args_preview"] != `{"command":"ls"}` {
		t.Fatalf("tool calls %v", c.ToolCalls)
	}
}

func TestOpenCodeResponsesBody(t *testing.T) {
	up := &capture{contentType: "application/json", body: `{"model":"m","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},` +
		`"output":[{"type":"reasoning"},{"type":"function_call","name":"read","arguments":"{}"}],"usage":{"input_tokens":7,"output_tokens":2}}`}
	h, sink := harnessGateway(up, map[string]string{})
	post(h, "/opencode/inference/openai/v1/responses", `{"model":"m"}`)
	c := sink.LLMCalls()[0]
	if c.InputTokens != 7 || c.OutputTokens != 2 || c.StopReason != "max_output_tokens" || len(c.ToolCalls) != 1 {
		t.Fatalf("call %+v", c)
	}
}

// What Command Code's /v1/generate streams: one AI SDK part per line, no SSE
// framing, and a content type the gateway must not rely on.
const commandCodeStream = `{"type":"start"}
{"type":"text-delta","id":"t1","text":"looking"}
{"type":"tool-call","toolCallId":"c1","toolName":"read_file","input":{"path":"store.py"}}
{"type":"finish","finishReason":"tool-calls","totalUsage":{"inputTokens":1000,"outputTokens":50,"inputTokenDetails":{"cacheReadTokens":600,"cacheWriteTokens":100}}}
`

func TestCommandCodeGenerateIsRelayedAndMetered(t *testing.T) {
	up := &capture{contentType: "text/plain; charset=utf-8", body: commandCodeStream}
	h, sink := harnessGateway(up, map[string]string{"commandcode": "user_real"})
	resp := post(h, "/commandcode/v1/generate",
		`{"config":{},"memory":null,"params":{"model":"recursive/flint-v1.1:free","messages":[],"stream":true}}`)
	if resp.Code != 200 || resp.Body.String() != commandCodeStream {
		t.Fatalf("status %d body %q", resp.Code, resp.Body)
	}
	if up.got.URL.String() != "https://api.commandcode.ai/v1/generate" || up.got.Header.Get("Authorization") != "Bearer user_real" {
		t.Fatalf("upstream %s auth %q", up.got.URL, up.got.Header.Get("Authorization"))
	}
	if strings.Contains(string(up.sent), "stream_options") {
		t.Fatalf("body changed: %s", up.sent)
	}
	c := sink.LLMCalls()[0]
	if c.Provider != "commandcode" || c.Model != "recursive/flint-v1.1:free" || c.InputTokens != 1000 ||
		c.OutputTokens != 50 || c.StopReason != "tool-calls" || !c.CostUSD.IsZero() || c.Error != "" {
		t.Fatalf("call %+v", c)
	}
	if len(c.ToolCalls) != 1 || c.ToolCalls[0]["name"] != "read_file" || c.ToolCalls[0]["args_preview"] != `{"path":"store.py"}` {
		t.Fatalf("tool calls %v", c.ToolCalls)
	}
}

func TestCommandCodeStreamError(t *testing.T) {
	up := &capture{contentType: "application/x-ndjson", body: `{"type":"error","error":{"message":"insufficient credits","statusCode":402}}` + "\n"}
	h, sink := harnessGateway(up, map[string]string{"commandcode": "user_real"})
	post(h, "/commandcode/v1/generate", `{"params":{"model":"claude-x","stream":true}}`)
	if c := sink.LLMCalls()[0]; !strings.Contains(c.Error, "insufficient credits") {
		t.Fatalf("call %+v", c)
	}
}

func TestCommandCodeAccountLookupsAreRelayedNotRecorded(t *testing.T) {
	up := &capture{contentType: "application/json", body: `{"id":"u1"}`}
	h, sink := harnessGateway(up, map[string]string{"commandcode": "user_real"})
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/commandcode/v1/billing/credits?scope=me", nil)
	req.Header.Set("Authorization", "Bearer gk_x")
	h.ServeHTTP(resp, req)
	if resp.Code != 200 || resp.Body.String() != `{"id":"u1"}` {
		t.Fatalf("status %d body %s", resp.Code, resp.Body)
	}
	if up.got.URL.String() != "https://api.commandcode.ai/v1/billing/credits?scope=me" || up.got.Header.Get("Authorization") != "Bearer user_real" {
		t.Fatalf("upstream %s auth %q", up.got.URL, up.got.Header.Get("Authorization"))
	}
	if n := len(sink.LLMCalls()); n != 0 {
		t.Fatalf("%d calls recorded", n)
	}
}

func TestCommandCodeOtherEndpointsAreClosed(t *testing.T) {
	up := &capture{contentType: "application/json", body: `{}`}
	h, _ := harnessGateway(up, map[string]string{"commandcode": "user_real"})
	for _, path := range []string{"/commandcode/v1/web-fetch", "/commandcode/v1/lifecycle-events", "/commandcode/v1/sandbox/start"} {
		if resp := post(h, path, `{}`); resp.Code != http.StatusNotFound && resp.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d", path, resp.Code)
		}
	}
	if up.got != nil {
		t.Fatalf("forwarded %s", up.got.URL)
	}
}

func TestCommandCodeNeedsATenantKey(t *testing.T) {
	up := &capture{contentType: "application/json", body: `{}`}
	h, _ := harnessGateway(up, map[string]string{})
	if resp := post(h, "/commandcode/v1/generate", `{"params":{"model":"m"}}`); resp.Code != http.StatusForbidden {
		t.Fatalf("status %d", resp.Code)
	}
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/commandcode/v1/whoami", nil)
	req.Header.Set("Authorization", "Bearer gk_x")
	h.ServeHTTP(resp, req)
	if resp.Code != http.StatusForbidden || up.got != nil {
		t.Fatalf("status %d, forwarded %v", resp.Code, up.got != nil)
	}
}

func TestRelayRefusesAnUnknownKey(t *testing.T) {
	up := &capture{contentType: "application/json", body: `{}`}
	h := New(staticResolver{nil}, &telemetry.MemorySink{}, &http.Client{Transport: up})
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/commandcode/v1/whoami", nil)
	req.Header.Set("Authorization", "Bearer gk_x")
	h.ServeHTTP(resp, req)
	if resp.Code != http.StatusUnauthorized || up.got != nil {
		t.Fatalf("status %d, forwarded %v", resp.Code, up.got != nil)
	}
}

func TestFreeModelsArePriced(t *testing.T) {
	for _, tc := range []struct{ provider, model string }{
		{"opencode", "deepseek-v4.1-flash-free"}, {"opencode", "big-pickle"},
		{"commandcode", "recursive/flint-v1.1:free"}, {"openrouter", "google/gemma-4-31b-it:free"},
	} {
		if p, ok := LookupPrice(tc.provider, tc.model); !ok || p.Input != 0 || p.Output != 0 {
			t.Errorf("%s/%s: %+v %v", tc.provider, tc.model, p, ok)
		}
	}
	if _, ok := LookupPrice("anthropic", "made-up-free"); ok {
		t.Error("only free tiers' suffixes count")
	}
}
