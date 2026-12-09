// Command api serves the HTTP API.
//
//	go run ./cmd/api              (from backend/; reads .env)
//	go run ./cmd/api -addr :8010
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/joho/godotenv"

	"github.com/aadarshkt/agent-orch/backend/internal/api"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/hunt"
	"github.com/aadarshkt/agent-orch/backend/internal/serve"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

func main() {
	_ = godotenv.Load() // .env in the working directory, if any; real env wins
	addr := flag.String("addr", ":8010", "listen address")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, *addr); err != nil {
		fmt.Fprintln(os.Stderr, "[api]", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, addr string) error {
	if err := tenancy.RequirePepper(); err != nil {
		return err
	}
	// Tenant-scoped requests run as the orch_tenant role under row-level
	// security (migration 00003); see tenancy.ConfigureRLS.
	pool, err := db.OpenWith(ctx, db.URL(), tenancy.ConfigureRLS)
	if err != nil {
		return err
	}
	defer pool.Close()
	// Hunts move between phases in the background. The reconciler works
	// across tenants, so it runs on the pool without a Principal (the table
	// owner, which row-level security doesn't apply to). Several API
	// processes may all run one: a hunt's row stays locked while it
	// advances. HUNT_RECONCILER=0 turns it off.
	if os.Getenv("HUNT_RECONCILER") != "0" {
		go (&hunt.Reconciler{DB: pool}).Run(ctx)
	}
	return serve.Run(ctx, "api", addr, api.New(pool))
}
