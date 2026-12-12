package gateway

// Streaming responses. BUILD_GUIDE step 10.
//
// A streamed answer is relayed chunk by chunk as it arrives (flushing after
// each), while a parser reads the same bytes on the side for what the trace
// needs: usage, stop reason and tool calls. The call is recorded when the
// stream ends, however it ends: done, upstream error, or the client going
// away mid-stream (the tokens generated so far were still paid for).

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// passStream relays a streamed response and reads its usage on the way.
func (g *gateway) passStream(w http.ResponseWriter, resp *http.Response, c *call) {
	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)

	parser := newStreamParser(c)
	buf := make([]byte, 32<<10)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			parser.feed(chunk)
			if _, err := w.Write(chunk); err != nil {
				c.err = "client disconnected mid-stream"
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if errors.Is(readErr, io.EOF) {
			parser.finish()
			return
		}
		if readErr != nil {
			parser.finish()
			if resp.Request != nil && resp.Request.Context().Err() != nil {
				c.err = "client disconnected mid-stream"
			} else {
				c.err = "upstream stream broke: " + readErr.Error()
			}
			return
		}
	}
}

// withStreamUsage asks an OpenAI-style API to report usage in the last
// chunk of a stream (stream_options.include_usage), which it otherwise
// leaves out. A body that isn't a JSON object is left alone.
func withStreamUsage(body []byte) []byte {
	var req map[string]any
	if json.Unmarshal(body, &req) != nil || req == nil {
		return body
	}
	opts, _ := req["stream_options"].(map[string]any)
	if opts == nil {
		opts = map[string]any{}
	}
	if opts["include_usage"] == true {
		return body
	}
	opts["include_usage"] = true
	req["stream_options"] = opts
	out, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return out
}

// streamParser reads SSE `data:` lines as they arrive, across chunk
// boundaries (Command Code: bare NDJSON lines too).
type streamParser struct {
	c       *call
	partial []byte
	// tool calls by stream index, with their arguments accumulated
	tools map[int]*streamTool
	order []int
}

type streamTool struct {
	name string
	args strings.Builder
}

func newStreamParser(c *call) *streamParser {
	return &streamParser{c: c, tools: map[int]*streamTool{}}
}

func (p *streamParser) feed(chunk []byte) {
	p.partial = append(p.partial, chunk...)
	for {
		i := bytes.IndexByte(p.partial, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimRight(p.partial[:i], "\r")
		p.partial = p.partial[i+1:]
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			p.event(bytes.TrimSpace(data))
		} else if p.c.rt.api == apiCommandCode {
			p.event(bytes.TrimSpace(line))
		}
	}
	// A single line can't hold a whole response: don't buffer without end.
	if len(p.partial) > maxResponseBytes {
		p.partial = nil
	}
}

func (p *streamParser) finish() {
	if len(p.partial) > 0 {
		p.feed([]byte("\n"))
	}
	for _, idx := range p.order {
		t := p.tools[idx]
		p.c.toolCalls = append(p.c.toolCalls, toolCall(t.name, t.args.String()))
	}
	p.order = nil
}

func (p *streamParser) tool(idx int) *streamTool {
	t, ok := p.tools[idx]
	if !ok {
		t = &streamTool{}
		p.tools[idx] = t
		p.order = append(p.order, idx)
	}
	return t
}

func (p *streamParser) appendArgs(t *streamTool, s string) {
	if t.args.Len() < argsPreview+1 {
		t.args.WriteString(s)
	}
}

func (p *streamParser) event(data []byte) {
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return
	}
	switch p.c.rt.api {
	case apiAnthropic:
		p.anthropicEvent(data)
	case apiResponses:
		p.responsesEvent(data)
	case apiCommandCode:
		p.commandCodeEvent(data)
	default:
		p.openAIEvent(data)
	}
}

// responsesEvent reads one Responses API stream event:
//
//	response.output_item.done           a finished output item; a
//	                                    function_call has its name and
//	                                    arguments whole
//	response.completed / .incomplete /  the final response object: model,
//	response.failed                     status, usage
//	error                               a stream error
func (p *streamParser) responsesEvent(data []byte) {
	var ev struct {
		Type     string         `json:"type"`
		Item     responsesItem  `json:"item"`
		Response responsesReply `json:"response"`
		Message  string         `json:"message"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	switch ev.Type {
	case "response.created":
		if p.c.model == "" {
			p.c.model = ev.Response.Model
		}
	case "response.output_item.done":
		if ev.Item.Type == "function_call" {
			p.c.toolCalls = append(p.c.toolCalls, toolCall(ev.Item.Name, ev.Item.Arguments))
		}
	case "response.completed", "response.incomplete", "response.failed":
		p.c.readResponsesReply(ev.Response)
	case "error":
		p.c.err = "stream error: " + preview(string(data), errorPreview)
	}
}

// commandCodeEvent reads one Command Code /v1/generate event (AI SDK
// stream parts, one JSON object per line):
//
//	tool-call  toolName, input
//	finish     finishReason, totalUsage {inputTokens (cache included),
//	           outputTokens, inputTokenDetails {cacheReadTokens,
//	           cacheWriteTokens}}
//	error      error (a string or {message})
func (p *streamParser) commandCodeEvent(data []byte) {
	var ev struct {
		Type         string          `json:"type"`
		ToolName     string          `json:"toolName"`
		Input        json.RawMessage `json:"input"`
		FinishReason string          `json:"finishReason"`
		TotalUsage   *struct {
			InputTokens       int `json:"inputTokens"`
			OutputTokens      int `json:"outputTokens"`
			InputTokenDetails struct {
				CacheReadTokens  int `json:"cacheReadTokens"`
				CacheWriteTokens int `json:"cacheWriteTokens"`
			} `json:"inputTokenDetails"`
		} `json:"totalUsage"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	switch ev.Type {
	case "tool-call":
		p.c.toolCalls = append(p.c.toolCalls, toolCall(ev.ToolName, string(ev.Input)))
	case "finish":
		if ev.FinishReason != "" {
			p.c.stopReason = ev.FinishReason
		}
		if u := ev.TotalUsage; u != nil {
			read := min(u.InputTokenDetails.CacheReadTokens, u.InputTokens)
			write := min(u.InputTokenDetails.CacheWriteTokens, u.InputTokens-read)
			p.c.usage = Usage{Input: u.InputTokens - read - write, Output: u.OutputTokens, CacheRead: read, CacheWrite: write}
		}
	case "error":
		p.c.err = "stream error: " + preview(string(data), errorPreview)
	}
}

// anthropicEvent reads one Messages API stream event:
//
//	message_start        message.model, message.usage (input and cache tokens)
//	content_block_start  a tool_use block's name
//	content_block_delta  input_json_delta: the tool's arguments, in pieces
//	message_delta        delta.stop_reason, usage.output_tokens (a running total)
func (p *streamParser) anthropicEvent(data []byte) {
	var ev struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message struct {
			Model string          `json:"model"`
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
		ContentBlock struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"content_block"`
		Delta struct {
			Type        string `json:"type"`
			PartialJSON string `json:"partial_json"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	switch ev.Type {
	case "message_start":
		if p.c.model == "" {
			p.c.model = ev.Message.Model
		}
		addAnthropicUsage(p.c, ev.Message.Usage, false)
	case "content_block_start":
		if ev.ContentBlock.Type == "tool_use" {
			p.tool(ev.Index).name = ev.ContentBlock.Name
		}
	case "content_block_delta":
		if ev.Delta.Type == "input_json_delta" {
			if t, ok := p.tools[ev.Index]; ok {
				p.appendArgs(t, ev.Delta.PartialJSON)
			}
		}
	case "message_delta":
		if ev.Delta.StopReason != "" {
			p.c.stopReason = ev.Delta.StopReason
		}
		addAnthropicUsage(p.c, ev.Usage, true)
	case "error":
		p.c.err = "stream error: " + preview(string(data), errorPreview)
	}
}

// openAIEvent reads one chat-completions chunk: tool call names and
// argument pieces from choices[0].delta, the finish reason, and the usage
// object of the final chunk.
func (p *streamParser) openAIEvent(data []byte) {
	var ev struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason *string `json:"finish_reason"`
			Delta        struct {
				ToolCalls []struct {
					Index    int `json:"index"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	if p.c.model == "" {
		p.c.model = ev.Model
	}
	if len(ev.Error) > 0 && string(ev.Error) != "null" {
		p.c.err = "stream error: " + preview(string(ev.Error), errorPreview)
	}
	for _, choice := range ev.Choices {
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			p.c.stopReason = *choice.FinishReason
		}
		for _, tc := range choice.Delta.ToolCalls {
			t := p.tool(tc.Index)
			if tc.Function.Name != "" {
				t.name = tc.Function.Name
			}
			p.appendArgs(t, tc.Function.Arguments)
		}
	}
	if len(ev.Usage) > 0 && string(ev.Usage) != "null" {
		addOpenAIUsage(p.c, ev.Usage)
	}
}
