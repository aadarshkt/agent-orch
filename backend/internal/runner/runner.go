package runner

// The data-plane process. One per host; runs up to Capacity sandboxes at
// once.
//
//	loop:
//	  heartbeat (runners row)
//	  ReapExpired()
//	  Claim(capacity - running)         -> start a goroutine per trial (RunTrial)
//	  Renew(held)                       -> cancel the trials whose lease was lost
//
//	RunTrial:
//	  issue gateway key -> stage workspace (repo, task files) -> sandbox.Run()
//	  (stream logs to the telemetry.Sink) -> grade -> upload out/ artifacts
//	  -> Classify -> Complete() -> revoke key -> destroy sandbox
//
// One goroutine per trial: 50-200 concurrent sandboxes per host is I/O
// waiting, not CPU. Give each trial its own context.Context, so a lost lease
// or a SIGTERM drain stops it by cancelling the context.
//
// BUILD_GUIDE steps 5 and 12.

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

type Config struct {
	RunnerID          string
	Capacity          int
	PollInterval      time.Duration
	HeartbeatInterval time.Duration
	WorkspaceRoot     string
	GatewayURL        string
}

func DefaultConfig() Config {
	host, _ := os.Hostname()
	return Config{
		RunnerID:          fmt.Sprintf("%s-runner", host),
		Capacity:          20,
		PollInterval:      time.Second,
		HeartbeatInterval: 10 * time.Second,
		WorkspaceRoot:     "/tmp/agent-orch/trials",
		GatewayURL:        "http://gateway:8020",
	}
}

type Runner struct {
	Config   Config
	DB       *pgxpool.Pool
	Provider sandbox.Provider
	Sink     telemetry.Sink

	mu      sync.Mutex
	running map[uuid.UUID]context.CancelFunc // trial id -> stops its goroutine
}

func New(cfg Config, pool *pgxpool.Pool, provider sandbox.Provider, sink telemetry.Sink) *Runner {
	return &Runner{
		Config:   cfg,
		DB:       pool,
		Provider: provider,
		Sink:     sink,
		running:  map[uuid.UUID]context.CancelFunc{},
	}
}

// Run is the loop above, until ctx is cancelled (SIGTERM). Then it stops
// claiming, lets running trials finish (or until a drain timeout), and
// returns.
func (r *Runner) Run(ctx context.Context) error {
	return todo.Step(5)
}

// RunTrial runs one trial end to end. It must ALWAYS reach Complete() and
// destroy the sandbox, whatever fails in between: defer is the whole job.
func (r *Runner) RunTrial(ctx context.Context, trial db.Trial) error {
	return todo.Step(5)
}

// ReapOrphans runs at startup: it removes containers labelled with this
// runner's id that no held lease accounts for (left by a crash). Needs
// sandbox labels (step 3).
func (r *Runner) ReapOrphans(ctx context.Context) error {
	return todo.Step(12)
}
