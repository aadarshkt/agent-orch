// Command gateway measures the gateway's added latency per proxied call
// (BUILD_GUIDE step 7 and 15; target: under 10ms at p99). It times the same
// request against a local fake provider directly and through the gateway,
// and reports the difference. Key resolution and spend use in-memory fakes,
// so this is the proxy's own overhead; a database-backed resolver adds its
// lookup (one indexed read and two small writes per call).
//
//	go run ./bench/gateway -requests 5000 -concurrency 16
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/bench/benchdb"
	"github.com/aadarshkt/agent-orch/backend/internal/gateway"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
)

type resolver struct{ access *gateway.TrialAccess }

func (r resolver) Resolve(context.Context, string) (*gateway.TrialAccess, error) {
	return r.access, nil
}
func (r resolver) AddSpend(context.Context, uuid.UUID, decimal.Decimal, int, int) error {
	return nil
}

// discard is a sink that drops records (the real sink batches off the
// request path).
type discard struct{}

func (discard) Emit(telemetry.TrialEvent)     {}
func (discard) EmitLLMCall(telemetry.LLMCall) {}
func (discard) Flush(context.Context) error   { return nil }

var reply = []byte(`{"id":"msg","type":"message","model":"claude-opus-5-5","content":[{"type":"text","text":"hi"}],` +
	`"stop_reason":"end_turn","usage":{"input_tokens":1200,"output_tokens":300}}`)

func main() {
	requests := flag.Int("requests", 5000, "requests per round")
	concurrency := flag.Int("concurrency", 16, "concurrent clients")
	flag.Parse()

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
	}))
	defer provider.Close()
	gateway.Upstreams["anthropic"] = provider.URL

	access := &gateway.TrialAccess{TrialID: uuid.New(), ProviderKeys: map[string]string{"anthropic": "sk-bench"}}
	upstream := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: *concurrency * 2}}
	gw := httptest.NewServer(gateway.New(resolver{access}, discard{}, upstream))
	defer gw.Close()

	body := bytes.Repeat([]byte("x"), 8<<10) // an 8 KB prompt
	payload := []byte(fmt.Sprintf(`{"model":"claude-opus-5-5","max_tokens":1024,"messages":[{"role":"user","content":%q}]}`, body))

	fmt.Printf("%d requests, %d clients, 8 KB prompt\n", *requests, *concurrency)
	direct := measure(provider.URL+"/v1/messages", payload, *requests, *concurrency)
	proxied := measure(gw.URL+"/anthropic/v1/messages", payload, *requests, *concurrency)
	d50, _, d99 := benchdb.Percentiles(direct)
	g50, _, g99 := benchdb.Percentiles(proxied)
	fmt.Printf("  direct    p50 %s  p99 %s\n", benchdb.Fmt(d50), benchdb.Fmt(d99))
	fmt.Printf("  gateway   p50 %s  p99 %s\n", benchdb.Fmt(g50), benchdb.Fmt(g99))
	fmt.Printf("  overhead  p50 %s  p99 %s  (target: p99 under 10ms)\n", benchdb.Fmt(g50-d50), benchdb.Fmt(g99-d99))
	if g99-d99 > 10*time.Millisecond {
		os.Exit(1)
	}
}

func measure(url string, payload []byte, requests, concurrency int) []time.Duration {
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: concurrency}}
	jobs := make(chan struct{}, requests)
	for range requests {
		jobs <- struct{}{}
	}
	close(jobs)
	var mu sync.Mutex
	var out []time.Duration
	var wg sync.WaitGroup
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				req, _ := http.NewRequest("POST", url, bytes.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("x-api-key", "gk_bench")
				start := time.Now()
				resp, err := client.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
				mu.Lock()
				out = append(out, time.Since(start))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out
}
