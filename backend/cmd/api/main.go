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
	"github.com/aadarshkt/agent-orch/backend/internal/serve"
	"github.com/aadarshkt/agent-orch/backend/internal/swarm"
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
	// Swarms move to their next phase from here; SWARM_CONTROLLER=0 turns
	// that off for an API replica that shouldn't (any number may run it).
	if os.Getenv("SWARM_CONTROLLER") != "0" {
		go (&swarm.Controller{DB: pool}).Run(ctx)
	}
	return serve.Run(ctx, "api", addr, api.New(pool))
}
