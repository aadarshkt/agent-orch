package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
)

// sseTransport answers with a stream written by write, after recording the
// request body.
type sseTransport struct {
	write func(w *io.PipeWriter, req *http.Request)
	body  []byte
}

func (s *sseTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	s.body, _ = io.ReadAll(r.Body)
	pr, pw := io.Pipe()
	go s.write(pw, r)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: pr, Request: r}, nil
}

func streamGateway(tr http.RoundTripper) (http.Handler, *telemetry.MemorySink) {
	sink := &telemetry.MemorySink{}
	access := &TrialAccess{TrialID: uuid.New(), ProviderKeys: map[string]string{"anthropic": "sk", "openai": "sk"}}
	return New(staticResolver{access}, sink, &http.Client{Transport: tr}), sink
}

const anthropicStream = `event: message_start
data: {"type":"message_start","message":{"model":"claude-opus-5-5","usage":{"input_tokens":100,"cache_read_input_tokens":50,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"bash"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"cmd\":"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"ls\"}"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":42}}

event: message_stop
data: {"type":"message_stop"}

`

func TestAnthropicStreamIsRelayedAndMetered(t *testing.T) {
	tr := &sseTransport{write: func(w *io.PipeWriter, _ *http.Request) {
		// Split mid-line to prove lines are reassembled across chunks.
		for i := 0; i < len(anthropicStream); i += 37 {
			_, _ = w.Write([]byte(anthropicStream[i:min(i+37, len(anthropicStream))]))
		}
		w.Close()
	}}
	h, sink := streamGateway(tr)
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/anthropic/v1/messages", strings.NewReader(`{"model":"claude-opus-5-5","stream":true}`))
	req.Header.Set("x-api-key", "gk_x")
	h.ServeHTTP(resp, req)
	if resp.Body.String() != anthropicStream {
		t.Fatal("the stream must reach the client byte for byte")
	}
	calls := sink.LLMCalls()
	if len(calls) != 1 {
		t.Fatalf("%d calls", len(calls))
	}
	c := calls[0]
	if c.InputTokens != 150 || c.OutputTokens != 42 || c.StopReason != "tool_use" {
		t.Fatalf("usage %d/%d stop %q", c.InputTokens, c.OutputTokens, c.StopReason)
	}
	if len(c.ToolCalls) != 1 || c.ToolCalls[0]["name"] != "bash" || c.ToolCalls[0]["args_preview"] != `{"cmd":"ls"}` {
		t.Fatalf("tool calls %v", c.ToolCalls)
	}
	if c.CostUSD.IsZero() {
		t.Fatal("a priced model's stream must have a cost")
	}
}

func TestOpenAIStreamAsksForUsage(t *testing.T) {
	tr := &sseTransport{write: func(w *io.PipeWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `data: {"model":"gpt-x","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"grep","arguments":"{\"q\""}}]}}]}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":5}}`+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		w.Close()
	}}
	h, sink := streamGateway(tr)
	req := httptest.NewRequest("POST", "/openai/v1/chat/completions", strings.NewReader(`{"model":"gpt-x","stream":true}`))
	req.Header.Set("Authorization", "Bearer gk_x")
	h.ServeHTTP(httptest.NewRecorder(), req)

	var sent map[string]any
	_ = json.Unmarshal(tr.body, &sent)
	if opts, _ := sent["stream_options"].(map[string]any); opts["include_usage"] != true {
		t.Fatalf("upstream body %s", tr.body)
	}
	c := sink.LLMCalls()[0]
	if c.InputTokens != 20 || c.OutputTokens != 5 || c.StopReason != "tool_calls" ||
		len(c.ToolCalls) != 1 || c.ToolCalls[0]["args_preview"] != `{"q":1}` {
		t.Fatalf("call %+v", c)
	}
}

func TestClientDisconnectMidStreamIsStillRecorded(t *testing.T) {
	tr := &sseTransport{write: func(w *io.PipeWriter, r *http.Request) {
		_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":70}}}`+"\n\n")
		<-r.Context().Done() // the model keeps "generating" until the client leaves
		w.CloseWithError(r.Context().Err())
	}}
	h, sink := streamGateway(tr)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("POST", "/anthropic/v1/messages", strings.NewReader(`{"model":"m","stream":true}`)).WithContext(ctx)
	req.Header.Set("x-api-key", "gk_x")
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	h.ServeHTTP(httptest.NewRecorder(), req)
	calls := sink.LLMCalls()
	if len(calls) != 1 || calls[0].InputTokens != 70 || !strings.Contains(calls[0].Error, "disconnected") {
		t.Fatalf("calls %+v", calls)
	}
}
