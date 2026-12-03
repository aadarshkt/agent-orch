// Command auth measures authenticated API throughput: requests/second for
// GET /experiments with 1 API key in the table, then with 10k (BUILD_GUIDE
// step 15). Lookup is by a unique prefix, so the second number should
// match the first; if it doesn't, find out why.
//
//	BENCH_DATABASE_URL=... go run ./bench/auth -duration 10s -concurrency 16
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/bench/benchdb"
	"github.com/aadarshkt/agent-orch/backend/internal/api"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

func main() {
	duration := flag.Duration("duration", 10*time.Second, "how long each round runs")
	concurrency := flag.Int("concurrency", 16, "concurrent clients")
	keys := flag.Int("keys", 10_000, "keys in the table for the second round")
	flag.Parse()
	if err := run(*duration, *concurrency, *keys); err != nil {
		fmt.Fprintln(os.Stderr, "bench/auth:", err)
		os.Exit(1)
	}
}

func run(duration time.Duration, concurrency, keys int) error {
	if os.Getenv(tenancy.PepperEnv) == "" {
		os.Setenv(tenancy.PepperEnv, "bench-pepper")
	}
	ctx := context.Background()
	schema, err := benchdb.New(ctx)
	if err != nil {
		return err
	}
	defer schema.Drop()
	pool, err := schema.Open(ctx, int32(concurrency+4), tenancy.ConfigureRLS)
	if err != nil {
		return err
	}
	defer pool.Close()

	var tenantID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ('bench', 'bench') RETURNING id`).Scan(&tenantID); err != nil {
		return err
	}
	key := tenancy.GenerateKey("ak")
	if _, err := pool.Exec(ctx, `INSERT INTO api_keys (tenant_id, name, prefix, key_hash, role) VALUES ($1, 'k', $2, $3, 'member')`,
		tenantID, key.Prefix, key.KeyHash); err != nil {
		return err
	}
	srv := httptest.NewServer(api.New(pool))
	defer srv.Close()

	fmt.Printf("GET /experiments, %d clients, %s per round\n", concurrency, duration)
	round(srv.URL, key.Plaintext, duration, concurrency, "1 key")

	if _, err := pool.Exec(ctx, `INSERT INTO api_keys (tenant_id, name, prefix, key_hash, role)
		SELECT $1, 'k', substr(md5(g::text), 1, 8), md5(g::text || 'h'), 'member'
		FROM generate_series(1, $2) g ON CONFLICT (prefix) DO NOTHING`, tenantID, keys); err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `ANALYZE api_keys`); err != nil {
		return err
	}
	round(srv.URL, key.Plaintext, duration, concurrency, fmt.Sprintf("%d keys", keys+1))
	return nil
}

func round(base, key string, duration time.Duration, concurrency int, label string) {
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: concurrency}}
	var ok, failed atomic.Int64
	var firstFailure atomic.Value
	var mu sync.Mutex
	var latencies []time.Duration
	deadline := time.Now().Add(duration)
	var wg sync.WaitGroup
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var local []time.Duration
			for time.Now().Before(deadline) {
				req, _ := http.NewRequest("GET", base+"/experiments", nil)
				req.Header.Set("Authorization", "Bearer "+key)
				start := time.Now()
				resp, err := client.Do(req)
				if err != nil || resp.StatusCode != 200 {
					failed.Add(1)
					if err != nil {
						firstFailure.CompareAndSwap(nil, err.Error())
					} else {
						msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
						firstFailure.CompareAndSwap(nil, fmt.Sprintf("%d %s", resp.StatusCode, msg))
					}
				} else {
					ok.Add(1)
					local = append(local, time.Since(start))
				}
				if resp != nil {
					// Drain before closing, or the connection can't be
					// reused and the client runs out of local ports.
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
			}
			mu.Lock()
			latencies = append(latencies, local...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	p50, _, p99 := benchdb.Percentiles(latencies)
	fmt.Printf("  %-12s %8.0f req/s  p50 %s  p99 %s  (%d failed)\n", label,
		float64(ok.Load())/duration.Seconds(), benchdb.Fmt(p50), benchdb.Fmt(p99), failed.Load())
	if f := firstFailure.Load(); f != nil {
		fmt.Printf("  first failure: %v\n", f)
	}
}
