// Command runner is the data-plane process: it leases trials and runs them
// in sandboxes. One per host.
//
//	go run ./cmd/runner
//
// Settings come from the environment: RUNNER_CAPACITY, RUNNER_ID,
// WORKSPACE_ROOT, GATEWAY_URL, GATEWAY_NETWORK, GIT_CACHE_ROOT,
// KEEP_WORKSPACES=1, SANDBOX_OCI_RUNTIME (e.g. runsc), OFF_PEAK_ONLY=true,
// DATABASE_URL, API_KEY_PEPPER, and S3_BUCKET for artifacts.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/joho/godotenv"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/offpeak"
	"github.com/aadarshkt/agent-orch/backend/internal/runner"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
	"github.com/aadarshkt/agent-orch/backend/internal/storage"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

func main() {
	_ = godotenv.Load()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := run(ctx)
	if errors.Is(err, todo.ErrNotBuilt) {
		fmt.Fprintln(os.Stderr, "[runner] not built yet:", err)
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[runner]", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	cfg := runner.DefaultConfig()
	if v := os.Getenv("RUNNER_CAPACITY"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return fmt.Errorf("RUNNER_CAPACITY must be a positive integer, got %q", v)
		}
		cfg.Capacity = n
	}
	if v := os.Getenv("WORKSPACE_ROOT"); v != "" {
		cfg.WorkspaceRoot = v
	}
	cfg.GatewayURL = "http://localhost:8020"
	if v := os.Getenv("GATEWAY_URL"); v != "" {
		cfg.GatewayURL = v
	}
	cfg.GatewayNetwork = os.Getenv("GATEWAY_NETWORK")
	cfg.GitCacheRoot = os.Getenv("GIT_CACHE_ROOT")
	cfg.KeepWorkspaces = os.Getenv("KEEP_WORKSPACES") == "1"
	cfg.OCIRuntime = os.Getenv("SANDBOX_OCI_RUNTIME")
	if v := os.Getenv("RUNNER_ID"); v != "" {
		cfg.RunnerID = v
	}
	if v := os.Getenv(offpeak.EnvVar); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("%s must be true or false, got %q", offpeak.EnvVar, v)
		}
		cfg.OffPeakOnly = on
	}
	if cfg.OffPeakOnly {
		fmt.Fprintf(os.Stderr, "[runner] %s: no new trials in DeepSeek peak hours (%s) or the %v before\n", offpeak.EnvVar, offpeak.Describe, offpeak.Lead)
	}
	if err := tenancy.RequirePepper(); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.WorkspaceRoot, 0o700); err != nil {
		return err
	}
	artifacts, err := storage.FromEnv(ctx)
	if err != nil {
		return err
	}

	pool, err := db.Open(ctx, db.URL())
	if err != nil {
		return err
	}
	defer pool.Close()

	sink := telemetry.NewPostgresBatchSink(pool)
	// The sink outlives the runner's drain: it stops only after the last
	// trial has emitted its final status.
	sinkCtx, stopSink := context.WithCancel(context.WithoutCancel(ctx))
	sinkDone := make(chan struct{})
	go func() { sink.Run(sinkCtx); close(sinkDone) }()
	defer func() { stopSink(); <-sinkDone }()

	r := runner.New(cfg, pool, sandbox.NewDockerProvider(), sink)
	r.Artifacts = artifacts
	if os.Getenv(tenancy.MasterKeyEnv) != "" {
		if r.Secrets, err = tenancy.SecretBoxFromEnv(); err != nil {
			return err
		}
	}
	return r.Run(ctx)
}
