// Command gateway serves the LLM gateway.
//
//	go run ./cmd/gateway -addr :8020
//
// Settings come from the environment: DATABASE_URL, API_KEY_PEPPER,
// SECRETS_MASTER_KEY (decrypts each tenant's provider keys), PRICING_FILE
// (optional), and GATEWAY_ENV_PROVIDER_KEYS=1 to let tenants without keys
// of their own use ANTHROPIC_API_KEY, OPENAI_API_KEY and OPENROUTER_API_KEY
// from this environment (single-tenant development only).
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
	if base := os.Getenv("LOCAL_LLM_BASE_URL"); base != "" {
		gateway.ConfigureLocal(base)
		slog.Info("self-hosted model server enabled", "base_url", base)
	}
	box, err := tenancy.SecretBoxFromEnv()
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, db.URL())
	if err != nil {
		return err
	}
	defer pool.Close()

	sink := telemetry.NewPostgresBatchSink(pool)
	sinkCtx, stopSink := context.WithCancel(context.WithoutCancel(ctx))
	sinkDone := make(chan struct{})
	go func() { sink.Run(sinkCtx); close(sinkDone) }()

	fallback := os.Getenv("GATEWAY_ENV_PROVIDER_KEYS") == "1"
	if fallback {
		slog.Warn("GATEWAY_ENV_PROVIDER_KEYS=1: tenants without their own provider keys use the gateway's; never on a shared deployment")
	}
	resolver := &gateway.DBResolver{DB: pool, ProviderKeys: gateway.TenantProviderKeys(pool, box, fallback)}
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
	// Requests have finished (graceful shutdown); write their calls.
	stopSink()
	<-sinkDone
	return err
}
