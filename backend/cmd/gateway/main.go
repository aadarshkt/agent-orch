// Command gateway serves the LLM gateway.
//
//	go run ./cmd/gateway -addr :8020
//
// Settings come from the environment: DATABASE_URL, API_KEY_PEPPER,
// PRICING_FILE (optional), and until tenant secrets exist the provider keys
// ANTHROPIC_API_KEY, OPENAI_API_KEY, OPENROUTER_API_KEY.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/gateway"
	"github.com/aadarshkt/agent-orch/backend/internal/serve"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

func main() {
	_ = godotenv.Load()
	addr := flag.String("addr", ":8020", "listen address")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, *addr); err != nil {
		fmt.Fprintln(os.Stderr, "[gateway]", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, addr string) error {
	if err := tenancy.RequirePepper(); err != nil {
		return err
	}
	if err := gateway.LoadPricesFromEnv(); err != nil {
		return err
	}
	pool, err := db.Open(ctx, db.URL())
	if err != nil {
		return err
	}
	defer pool.Close()

	sink := telemetry.NewPostgresBatchSink(pool)
	flushDone := make(chan struct{})
	go func() {
		defer close(flushDone)
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := sink.Flush(ctx); err != nil {
					slog.Error("flush llm calls", "err", err)
				}
			}
		}
	}()

	resolver := &gateway.DBResolver{DB: pool, ProviderKeys: gateway.EnvProviderKeys}
	// No overall client timeout: a streamed answer can legitimately run for
	// many minutes. Each request is bounded by its client's context.
	upstream := &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConnsPerHost:   100,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 10 * time.Minute,
		ForceAttemptHTTP2:     true,
	}}
	err = serve.Run(ctx, "gateway", addr, gateway.New(resolver, sink, upstream))
	<-flushDone
	finalCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if flushErr := sink.Flush(finalCtx); flushErr != nil {
		slog.Error("final flush", "err", flushErr)
	}
	return err
}
