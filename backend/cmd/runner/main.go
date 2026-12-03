// Command runner is the data-plane process: it leases trials and runs them
// in sandboxes. One per host.
//
//	go run ./cmd/runner
//
// Settings come from the environment: RUNNER_CAPACITY, WORKSPACE_ROOT,
// GATEWAY_URL, DATABASE_URL.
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
	"github.com/aadarshkt/agent-orch/backend/internal/runner"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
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

	pool, err := db.Open(ctx, db.URL())
	if err != nil {
		return err
	}
	defer pool.Close()

	r := runner.New(cfg, pool, sandbox.NewDockerProvider(), telemetry.NewPostgresBatchSink(pool))
	return r.Run(ctx)
}
