package gateway

// Streaming responses. BUILD_GUIDE step 10.

import "net/http"

// passStream relays a streamed response. Until step 10 it is buffered like
// any other body, so the agent gets its answer at the end, not as it comes.
func (g *gateway) passStream(w http.ResponseWriter, resp *http.Response, c *call) {
	g.passBody(w, resp, c)
}

// withStreamUsage asks an OpenAI-style API to report usage at the end of a
// stream (step 10).
func withStreamUsage(body []byte) []byte { return body }
