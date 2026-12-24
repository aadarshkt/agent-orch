// Package gateway is the LLM gateway: the only way out of a sandbox, and the
// source of all agent-level observability.
//
//	sandbox --(gk_ key)--> gateway --(tenant's real key)--> provider
//	                          |
//	                          +--> telemetry.LLMCall (tokens, cost, latency, tool calls)
//	                          +--> budget check (402 once the trial's budget is spent)
//
// It runs as its own service (cmd/gateway). New takes its dependencies as
// interfaces, so tests hand it fakes instead of the database and the real
// providers.
//
// Per-trial keys are the point: a key that leaks out of a sandbox works only
// through this gateway, only for its trial's budget, and dies when the trial
// ends. The real provider key never enters a sandbox.
//
// BUILD_GUIDE step 7 (non-streaming) and step 10 (streaming).
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
)

// Upstreams are the providers' base URLs.
var Upstreams = map[string]string{
	"anthropic":  "https://api.anthropic.com",
	"openai":     "https://api.openai.com/v1",
	"openrouter": "https://openrouter.ai/api/v1",
	// OpenCode Zen: free and paid models behind one key, at
	// /inference/<wire>/v1/... (opencode's own catalog says which wire).
	"opencode": "https://opencode.ai",
	// Command Code's own API, the one its CLI speaks (/v1/generate).
	"commandcode": "https://api.commandcode.ai",
	// A self-hosted, OpenAI-compatible server (Ollama, vLLM, llama.cpp,
	// LM Studio, SGLang). Empty until ConfigureLocal sets it from
	// LOCAL_LLM_BASE_URL; while empty, /local routes answer 503.
	"local": "",
}

// LocalProvider is the provider name of the self-hosted model server.
const LocalProvider = "local"

// ConfigureLocal points the local provider at a self-hosted server's
// OpenAI-compatible base URL, the one that ends in /v1 (Ollama:
// http://host:11434/v1, vLLM: http://host:8000/v1). An empty URL turns
// the provider off. Most servers ignore the API key; the gateway sends
// "local" unless the tenant or LOCAL_LLM_API_KEY sets one.
func ConfigureLocal(baseURL string) {
	Upstreams[LocalProvider] = strings.TrimRight(baseURL, "/")
}

// DefaultProviderKeys are used when a tenant has no key of its own for a
// provider. OpenCode Zen serves its free models to the key "public" (what
// the opencode CLI itself sends without an account), so free models need
// no setup; paid ones fail upstream until a real key is stored.
var DefaultProviderKeys = map[string]string{
	"opencode": "public",
	"local":    "local",
}

// TrialAccess is what a valid gateway key unlocks.
type TrialAccess struct {
	TenantID     uuid.UUID
	TrialID      uuid.UUID
	ProviderKeys map[string]string // provider -> real API key (decrypted tenant secret)
	BudgetUSD    decimal.NullDecimal
	SpentUSD     decimal.Decimal
}

type KeyResolver interface {
	// Resolve returns the TrialAccess for a live gateway key, or nil (and no
	// error) when the key is unknown, revoked, expired, or its trial is no
	// longer running.
	Resolve(ctx context.Context, presentedKey string) (*TrialAccess, error)
	// AddSpend adds one call's usage to the trial's running totals.
	AddSpend(ctx context.Context, trialID uuid.UUID, usd decimal.Decimal, inputTokens, outputTokens int) error
}

// SeqAllocator is optionally implemented by a KeyResolver that numbers a
// trial's calls durably (in the database), so the numbering survives a
// gateway restart and is shared by gateway replicas. Without it the gateway
// numbers calls in memory.
type SeqAllocator interface {
	NextSeq(ctx context.Context, trialID uuid.UUID) (int, error)
}

const (
	maxRequestBytes  = 32 << 20
	maxResponseBytes = 64 << 20
	// errorPreview bounds how much of an upstream error body is recorded.
	errorPreview = 2048
	// argsPreview bounds each tool call's recorded arguments.
	argsPreview = 300
	// recordTimeout bounds recording a call after the client is gone.
	recordTimeout = 10 * time.Second
)

// Wire formats the gateway reads usage, stop reasons and tool calls from.
const (
	apiAnthropic   = "anthropic"   // Messages API
	apiChat        = "chat"        // OpenAI chat completions
	apiResponses   = "responses"   // OpenAI Responses API
	apiCommandCode = "commandcode" // Command Code /v1/generate: NDJSON events
)

// route is one provider endpoint the gateway serves.
type route struct {
	provider string
	path     string // appended to Upstreams[provider]
	api      string // wire format; for a prefix route, set per request
	// prefix: the request's {path...} is appended to path, and the wire
	// format follows from how it ends (wireOf).
	prefix bool
}

// wireOf guesses an endpoint's wire format from its path.
func wireOf(path string) string {
	switch {
	case strings.HasSuffix(path, "/messages"):
		return apiAnthropic
	case strings.HasSuffix(path, "/responses"):
		return apiResponses
	default:
		return apiChat
	}
}

type gateway struct {
	resolver KeyResolver
	sink     telemetry.Sink
	upstream *http.Client

	mu   sync.Mutex
	seqs map[uuid.UUID]*seqCounter
}

type seqCounter struct {
	next     int
	lastUsed time.Time
}

// New builds the gateway handler.
//
// Routes (match what SDKs send when their base URL points here):
//
//	POST /anthropic/v1/messages
//	POST /openai/v1/chat/completions
//	POST /openrouter/api/v1/chat/completions
//	POST /opencode/inference/{path...}       OpenCode Zen (opencode CLI)
//	POST /opencode/zen/{path...}
//	POST /commandcode/v1/generate            Command Code (its CLI's protocol)
//	GET  /commandcode/v1/{path...}           account lookups the CLI makes
//	                                         first (whoami, credits); relayed,
//	                                         not recorded as model calls
//
// Per request:
//  1. Read the key from `x-api-key` (Anthropic) or `Authorization: Bearer`
//     (OpenAI style). Resolve it; unknown -> 401 in the provider's error
//     shape, so the agent's SDK reports it sensibly.
//  2. spent >= budget -> 402 without calling upstream.
//  3. Forward to Upstreams[provider] through upstream with the real key
//     swapped in. Strip the gk_ key from every header. Never log the real
//     key.
//  4. Streaming (`"stream": true`): pass SSE chunks through as they arrive
//     (http.Flusher), while accumulating usage from the stream.
//  5. Emit a telemetry.LLMCall (Seq per trial, from 0), call AddSpend.
func New(resolver KeyResolver, sink telemetry.Sink, upstream *http.Client) http.Handler {
	if upstream == nil {
		upstream = &http.Client{}
	}
	g := &gateway{resolver: resolver, sink: sink, upstream: upstream, seqs: map[uuid.UUID]*seqCounter{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ready": true})
	})
	mux.Handle("POST /anthropic/v1/messages", g.proxy(route{provider: "anthropic", path: "/v1/messages", api: apiAnthropic}))
	mux.Handle("POST /openai/v1/chat/completions", g.proxy(route{provider: "openai", path: "/chat/completions", api: apiChat}))
	mux.Handle("POST /openrouter/api/v1/chat/completions", g.proxy(route{provider: "openrouter", path: "/chat/completions", api: apiChat}))
	mux.Handle("POST /opencode/inference/{path...}", g.proxy(route{provider: "opencode", path: "/inference/", prefix: true}))
	mux.Handle("POST /opencode/zen/{path...}", g.proxy(route{provider: "opencode", path: "/zen/", prefix: true}))
	mux.Handle("POST /commandcode/v1/generate", g.proxy(route{provider: "commandcode", path: "/v1/generate", api: apiCommandCode}))
	mux.Handle("GET /commandcode/v1/{path...}", g.relay("commandcode", "/v1/"))
	// Self-hosted models: any POST under /local/v1/ (chat completions,
	// Responses, or an Anthropic-style /messages that Ollama and vLLM also
	// serve), plus GET for listing models.
	mux.Handle("POST /local/v1/{path...}", g.proxy(route{provider: LocalProvider, path: "/", prefix: true}))
	mux.Handle("GET /local/v1/{path...}", g.relay(LocalProvider, "/"))
	// The rest of Command Code's API (telemetry, sharing, web search and
	// fetch, cloud sandboxes) is not for a sandboxed agent: no route, 404.
	return mux
}

// call is what the gateway learns about one proxied request.
type call struct {
	rt         route
	access     *TrialAccess
	seq        int
	model      string
	stream     bool
	started    time.Time
	status     int
	usage      Usage
	reportedUS *decimal.Decimal // a cost the provider reported itself (OpenRouter)
	stopReason string
	toolCalls  []map[string]any
	err        string
}

func (g *gateway) proxy(base route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := base
		if rt.prefix {
			rt.path += r.PathValue("path")
			rt.api = wireOf(rt.path)
		}
		presented := presentedKey(r)
		access, err := g.resolver.Resolve(r.Context(), presented)
		if err != nil {
			slog.Error("resolve gateway key", "err", err)
			providerError(w, rt.provider, http.StatusServiceUnavailable, "gateway could not check the key; retry")
			return
		}
		if access == nil {
			// Never forwarded, never recorded: there is no trial to charge.
			providerError(w, rt.provider, http.StatusUnauthorized, "invalid gateway key (unknown, revoked, or its trial has ended)")
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
		if err != nil {
			providerError(w, rt.provider, http.StatusRequestEntityTooLarge, "request body too large or unreadable")
			return
		}
		c := &call{rt: rt, access: access, started: time.Now()}
		c.model, c.stream = requestShape(body)
		c.seq = g.nextSeq(r.Context(), access.TrialID)
		// Record whatever happens below, even if the client goes away.
		defer g.record(r.Context(), c)

		if access.BudgetUSD.Valid && access.SpentUSD.GreaterThanOrEqual(access.BudgetUSD.Decimal) {
			c.status, c.err = http.StatusPaymentRequired, "trial budget spent"
			providerError(w, rt.provider, http.StatusPaymentRequired,
				fmt.Sprintf("this trial's budget of $%s is spent", access.BudgetUSD.Decimal.StringFixed(2)))
			return
		}
		if Upstreams[rt.provider] == "" {
			c.status, c.err = http.StatusServiceUnavailable, "provider not configured"
			providerError(w, rt.provider, http.StatusServiceUnavailable,
				fmt.Sprintf("the %s provider is not configured on this gateway (set LOCAL_LLM_BASE_URL)", rt.provider))
			return
		}
		realKey := providerKey(access, rt.provider)
		if realKey == "" {
			c.status, c.err = http.StatusForbidden, "no provider key configured"
			providerError(w, rt.provider, http.StatusForbidden,
				fmt.Sprintf("no %s API key is configured for this tenant", rt.provider))
			return
		}
		if c.stream && rt.api == apiChat {
			body = withStreamUsage(body)
		}

		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, Upstreams[rt.provider]+rt.path, bytes.NewReader(body))
		if err != nil {
			c.status, c.err = http.StatusInternalServerError, err.Error()
			providerError(w, rt.provider, http.StatusInternalServerError, "gateway error")
			return
		}
		copyRequestHeaders(req.Header, r.Header, presented)
		setKey(req.Header, rt.api, realKey)

		resp, err := g.upstream.Do(req)
		if err != nil {
			c.status, c.err = http.StatusBadGateway, "upstream: "+redact(err.Error(), realKey)
			providerError(w, rt.provider, http.StatusBadGateway, "could not reach "+rt.provider)
			return
		}
		defer resp.Body.Close()
		c.status = resp.StatusCode

		// Command Code streams NDJSON, whatever its content type says.
		if c.stream && resp.StatusCode == http.StatusOK && (isEventStream(resp.Header) || rt.api == apiCommandCode) {
			g.passStream(w, resp, c)
			return
		}
		g.passBody(w, resp, c)
	})
}

// providerKey is the real key for a provider: the tenant's, else the
// provider's default (DefaultProviderKeys), else none.
func providerKey(access *TrialAccess, provider string) string {
	if key := access.ProviderKeys[provider]; key != "" {
		return key
	}
	return DefaultProviderKeys[provider]
}

func setKey(h http.Header, api, key string) {
	if api == apiAnthropic {
		h.Set("x-api-key", key)
	} else {
		h.Set("Authorization", "Bearer "+key)
	}
}

// relay forwards a GET under prefix to the provider with the real key
// swapped in, without recording it: an agent's account lookups (Command
// Code asks who it is and how many credits it has before its first model
// call) are not model calls. The gateway key must still be live.
func (g *gateway) relay(provider, prefix string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presented := presentedKey(r)
		access, err := g.resolver.Resolve(r.Context(), presented)
		if err != nil {
			slog.Error("resolve gateway key", "err", err)
			providerError(w, provider, http.StatusServiceUnavailable, "gateway could not check the key; retry")
			return
		}
		if access == nil {
			providerError(w, provider, http.StatusUnauthorized, "invalid gateway key (unknown, revoked, or its trial has ended)")
			return
		}
		if Upstreams[provider] == "" {
			providerError(w, provider, http.StatusServiceUnavailable, fmt.Sprintf("the %s provider is not configured on this gateway", provider))
			return
		}
		realKey := providerKey(access, provider)
		if realKey == "" {
			providerError(w, provider, http.StatusForbidden, fmt.Sprintf("no %s API key is configured for this tenant", provider))
			return
		}
		target := Upstreams[provider] + prefix + r.PathValue("path")
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
		if err != nil {
			providerError(w, provider, http.StatusInternalServerError, "gateway error")
			return
		}
		copyRequestHeaders(req.Header, r.Header, presented)
		setKey(req.Header, apiChat, realKey)
		resp, err := g.upstream.Do(req)
		if err != nil {
			slog.Warn("relay", "provider", provider, "err", redact(err.Error(), realKey))
			providerError(w, provider, http.StatusBadGateway, "could not reach "+provider)
			return
		}
		defer resp.Body.Close()
		copyResponseHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, maxResponseBytes))
	})
}

// passBody relays a whole (non-streaming) response and reads its usage.
func (g *gateway) passBody(w http.ResponseWriter, resp *http.Response, c *call) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		c.err = "reading upstream response: " + err.Error()
	}
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)

	if resp.StatusCode >= 400 {
		c.err = fmt.Sprintf("upstream %d: %s", resp.StatusCode, preview(string(raw), errorPreview))
	}
	parseResponse(c, raw)
}

// record emits the call to the trace and charges the trial. It runs on a
// context detached from the request: a client that disconnected still
// spent the tokens.
func (g *gateway) record(reqCtx context.Context, c *call) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), recordTimeout)
	defer cancel()
	cost := Cost(c.rt.provider, c.model, c.usage)
	if c.reportedUS != nil {
		cost = *c.reportedUS
	} else if _, priced := LookupPrice(c.rt.provider, c.model); !priced && c.usage.TotalInput()+c.usage.Output > 0 {
		if c.err == "" {
			c.err = "unpriced model: cost recorded as 0"
		}
	}
	g.sink.EmitLLMCall(telemetry.LLMCall{
		TenantID:     c.access.TenantID,
		TrialID:      c.access.TrialID,
		Seq:          c.seq,
		Provider:     c.rt.provider,
		Model:        c.model,
		StartedAt:    c.started.UTC(),
		DurationMS:   int(time.Since(c.started).Milliseconds()),
		StatusCode:   c.status,
		InputTokens:  c.usage.TotalInput(),
		OutputTokens: c.usage.Output,
		CostUSD:      cost,
		StopReason:   c.stopReason,
		ToolCalls:    c.toolCalls,
		Error:        c.err,
	})
	if c.usage.TotalInput()+c.usage.Output == 0 && cost.IsZero() {
		return
	}
	if err := g.resolver.AddSpend(ctx, c.access.TrialID, cost, c.usage.TotalInput(), c.usage.Output); err != nil {
		slog.Error("record spend", "trial", c.access.TrialID, "err", err)
	}
}

// nextSeq numbers a trial's calls from 0, durably when the resolver can.
func (g *gateway) nextSeq(ctx context.Context, trialID uuid.UUID) int {
	if alloc, ok := g.resolver.(SeqAllocator); ok {
		if seq, err := alloc.NextSeq(ctx, trialID); err == nil {
			return seq
		} else {
			slog.Error("allocate call seq", "trial", trialID, "err", err)
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	counter, ok := g.seqs[trialID]
	if !ok {
		counter = &seqCounter{}
		g.seqs[trialID] = counter
		// A trial's counter is dead once its key is: drop idle ones so a
		// long-running gateway doesn't keep one per trial forever.
		if len(g.seqs)%1024 == 0 {
			for id, c := range g.seqs {
				if now.Sub(c.lastUsed) > 24*time.Hour {
					delete(g.seqs, id)
				}
			}
		}
	}
	counter.lastUsed = now
	seq := counter.next
	counter.next++
	return seq
}

// ── request and response details ─────────────────────────────────────────

// presentedKey is the gateway key from x-api-key or a Bearer token.
func presentedKey(r *http.Request) string {
	if key := strings.TrimSpace(r.Header.Get("x-api-key")); key != "" {
		return key
	}
	if scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		return strings.TrimSpace(token)
	}
	return ""
}

// requestShape reads the model and the stream flag; a body that isn't JSON
// is forwarded as is and the provider answers it. Command Code nests both
// under "params".
func requestShape(body []byte) (model string, stream bool) {
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
		Params struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &req)
	if req.Model == "" && req.Params.Model != "" {
		return req.Params.Model, req.Params.Stream
	}
	return req.Model, req.Stream
}

// hopHeaders are never forwarded in either direction.
var hopHeaders = map[string]bool{
	"Connection": true, "Proxy-Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true,
	"Proxy-Authorization": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
}

// copyRequestHeaders copies the client's headers upstream, minus hop-by-hop
// ones, both auth headers (the real key is set after), anything carrying the
// gateway key, and Accept-Encoding (so Go's transport negotiates and
// decompresses, and the gateway can read usage).
func copyRequestHeaders(dst, src http.Header, presented string) {
	for name, values := range src {
		canon := http.CanonicalHeaderKey(name)
		switch {
		case hopHeaders[canon], canon == "Host", canon == "Content-Length", canon == "Authorization",
			canon == "X-Api-Key", canon == "Accept-Encoding", canon == "Cookie":
			continue
		}
		var kept []string
		for _, v := range values {
			if presented == "" || !strings.Contains(v, presented) {
				kept = append(kept, v)
			}
		}
		if len(kept) > 0 {
			dst[canon] = kept
		}
	}
}

func copyResponseHeaders(dst, src http.Header) {
	for name, values := range src {
		canon := http.CanonicalHeaderKey(name)
		// The transport already decompressed the body, and the length is
		// the server's to compute.
		if hopHeaders[canon] || canon == "Content-Length" || canon == "Content-Encoding" || canon == "Set-Cookie" {
			continue
		}
		dst[canon] = values
	}
}

// parseResponse reads usage, stop reason and tool calls from a whole
// response body of any of the wire formats.
func parseResponse(c *call, raw []byte) {
	switch c.rt.api {
	case apiResponses:
		parseResponsesBody(c, raw)
		return
	case apiCommandCode:
		// Not streamed, but still NDJSON events.
		p := newStreamParser(c)
		p.feed(raw)
		p.finish()
		return
	}
	var resp struct {
		Model      string `json:"model"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type  string          `json:"type"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				ToolCalls []struct {
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return
	}
	if c.model == "" {
		c.model = resp.Model
	}
	if c.rt.api == apiAnthropic {
		c.stopReason = resp.StopReason
		for _, block := range resp.Content {
			if block.Type == "tool_use" {
				c.toolCalls = append(c.toolCalls, toolCall(block.Name, string(block.Input)))
			}
		}
		addAnthropicUsage(c, resp.Usage, false)
		return
	}
	if len(resp.Choices) > 0 {
		c.stopReason = resp.Choices[0].FinishReason
		for _, tc := range resp.Choices[0].Message.ToolCalls {
			c.toolCalls = append(c.toolCalls, toolCall(tc.Function.Name, tc.Function.Arguments))
		}
	}
	addOpenAIUsage(c, resp.Usage)
}

// addAnthropicUsage reads a Messages API usage object. input_tokens there
// excludes cache reads and writes, which are counted separately.
// Streaming sends output_tokens as a running total, so it replaces rather
// than adds.
func addAnthropicUsage(c *call, raw json.RawMessage, delta bool) {
	var u struct {
		InputTokens              *int `json:"input_tokens"`
		OutputTokens             *int `json:"output_tokens"`
		CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
		CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &u) != nil {
		return
	}
	set := func(dst *int, v *int) {
		if v != nil && (!delta || *v > 0) {
			*dst = *v
		}
	}
	set(&c.usage.Input, u.InputTokens)
	set(&c.usage.Output, u.OutputTokens)
	set(&c.usage.CacheRead, u.CacheReadInputTokens)
	set(&c.usage.CacheWrite, u.CacheCreationInputTokens)
}

// addOpenAIUsage reads a chat-completions usage object. prompt_tokens there
// includes cached tokens; OpenRouter adds the call's cost in USD.
func addOpenAIUsage(c *call, raw json.RawMessage) {
	var u struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		Cost *float64 `json:"cost"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &u) != nil {
		return
	}
	cached := min(u.PromptTokensDetails.CachedTokens, u.PromptTokens)
	c.usage = Usage{Input: u.PromptTokens - cached, Output: u.CompletionTokens, CacheRead: cached}
	if u.Cost != nil {
		cost := decimal.NewFromFloat(*u.Cost)
		c.reportedUS = &cost
	}
}

// parseResponsesBody reads a whole Responses API reply: usage, status, and
// the function calls among its output items.
func parseResponsesBody(c *call, raw []byte) {
	var resp responsesReply
	if json.Unmarshal(raw, &resp) != nil {
		return
	}
	c.readResponsesReply(resp)
}

// responsesReply is the part of a Responses API response object the gateway
// reads, in a whole reply and in the response.completed stream event.
type responsesReply struct {
	Model             string `json:"model"`
	Status            string `json:"status"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Output []responsesItem `json:"output"`
	Usage  json.RawMessage `json:"usage"`
	Error  json.RawMessage `json:"error"`
}

type responsesItem struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func (c *call) readResponsesReply(r responsesReply) {
	if c.model == "" {
		c.model = r.Model
	}
	c.stopReason = r.Status
	if r.IncompleteDetails != nil && r.IncompleteDetails.Reason != "" {
		c.stopReason = r.IncompleteDetails.Reason
	}
	if len(r.Error) > 0 && string(r.Error) != "null" {
		c.err = "response error: " + preview(string(r.Error), errorPreview)
	}
	if len(c.toolCalls) == 0 {
		for _, item := range r.Output {
			if item.Type == "function_call" {
				c.toolCalls = append(c.toolCalls, toolCall(item.Name, item.Arguments))
			}
		}
	}
	addResponsesUsage(c, r.Usage)
}

// addResponsesUsage reads a Responses API usage object. input_tokens
// includes cached tokens, as in chat completions.
func addResponsesUsage(c *call, raw json.RawMessage) {
	var u struct {
		InputTokens        int `json:"input_tokens"`
		OutputTokens       int `json:"output_tokens"`
		InputTokensDetails struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		Cost *float64 `json:"cost"`
	}
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &u) != nil {
		return
	}
	cached := min(u.InputTokensDetails.CachedTokens, u.InputTokens)
	c.usage = Usage{Input: u.InputTokens - cached, Output: u.OutputTokens, CacheRead: cached}
	if u.Cost != nil {
		cost := decimal.NewFromFloat(*u.Cost)
		c.reportedUS = &cost
	}
}

func toolCall(name, args string) map[string]any {
	return map[string]any{"name": name, "args_preview": preview(args, argsPreview)}
}

func preview(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// redact removes a secret from text that may be logged or recorded.
func redact(text, secret string) string {
	if secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "[redacted]")
}

// providerError answers in the calling SDK's error shape, so the agent's
// SDK surfaces a sensible message instead of a parse failure.
func providerError(w http.ResponseWriter, provider string, status int, message string) {
	if provider == "anthropic" {
		kind := map[int]string{
			http.StatusUnauthorized: "authentication_error", http.StatusPaymentRequired: "billing_error",
			http.StatusForbidden: "permission_error", http.StatusRequestEntityTooLarge: "request_too_large",
		}[status]
		if kind == "" {
			kind = "api_error"
		}
		writeJSON(w, status, map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}})
		return
	}
	code := map[int]string{
		http.StatusUnauthorized: "invalid_api_key", http.StatusPaymentRequired: "insufficient_quota",
		http.StatusForbidden: "permission_denied",
	}[status]
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": message, "type": "invalid_request_error", "code": code}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func isEventStream(h http.Header) bool {
	return strings.HasPrefix(h.Get("Content-Type"), "text/event-stream")
}
