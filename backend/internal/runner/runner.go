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
// waiting, not CPU. Each trial has its own context.Context, cancelled with a
// cause (a lost lease, a cancel request, shutdown), so RunTrial knows why it
// was stopped and records the right outcome.
//
// BUILD_GUIDE steps 5 and 12.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
	"github.com/aadarshkt/agent-orch/backend/internal/storage"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

type Config struct {
	RunnerID          string
	Capacity          int
	PollInterval      time.Duration
	HeartbeatInterval time.Duration
	WorkspaceRoot     string
	// GatewayURL is the gateway's address as a sandbox on the gateway
	// network sees it.
	GatewayURL string
	// GatewayNetwork is the Docker network `gateway-only` sandboxes join: an
	// internal network whose only other member is the gateway (step 8).
	GatewayNetwork string
	// GitCacheRoot caches task repo checkouts, shared by every trial on the
	// host.
	GitCacheRoot string
	// KeepWorkspaces leaves each trial's workspace on disk after it ends,
	// for debugging. The env file (it holds the gateway key) is always
	// removed.
	KeepWorkspaces bool
	// DrainTimeout is how long a stopping runner lets running trials
	// finish before cancelling them.
	DrainTimeout time.Duration
	Version      string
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
		DrainTimeout:      5 * time.Minute,
		Version:           "dev",
	}
}

// Why a trial's context was cancelled (context.Cause).
var (
	errCancelRequested = errors.New("the experiment was cancelled")
	errLeaseLost       = errors.New("the runner lost the trial's lease")
	errShutdown        = errors.New("the runner is shutting down")
)

type Runner struct {
	Config    Config
	DB        *pgxpool.Pool
	Provider  sandbox.Provider
	Sink      telemetry.Sink
	Artifacts storage.Store // nil: out/ files are not kept

	mu      sync.Mutex
	running map[uuid.UUID]context.CancelCauseFunc // trial id -> stops its goroutine
	wg      sync.WaitGroup
}

func New(cfg Config, pool *pgxpool.Pool, provider sandbox.Provider, sink telemetry.Sink) *Runner {
	return &Runner{
		Config:   cfg,
		DB:       pool,
		Provider: provider,
		Sink:     sink,
		running:  map[uuid.UUID]context.CancelCauseFunc{},
	}
}

// Run is the loop above, until ctx is cancelled (SIGTERM). Then it stops
// claiming, lets running trials finish (or until a drain timeout), and
// returns.
func (r *Runner) Run(ctx context.Context) error {
	slog.Info("runner started", "id", r.Config.RunnerID, "capacity", r.Config.Capacity)
	ticker := time.NewTicker(r.Config.PollInterval)
	defer ticker.Stop()
	for {
		if err := r.claimAndStart(ctx); err != nil && ctx.Err() == nil {
			slog.Error("claim failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return r.drain()
		case <-ticker.C:
		}
	}
}

// claimAndStart claims up to the free capacity and starts a goroutine per
// claimed trial.
func (r *Runner) claimAndStart(ctx context.Context) error {
	free := r.Config.Capacity - r.runningCount()
	if free <= 0 {
		return nil
	}
	var claimed []db.Trial
	err := pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		var err error
		claimed, err = Claim(ctx, tx, r.Config.RunnerID, free, time.Now(), LeaseDuration)
		return err
	})
	if err != nil {
		return err
	}
	for _, trial := range claimed {
		r.start(trial)
	}
	return nil
}

// start runs a trial in its own goroutine with its own context. The trial
// context is not derived from the loop's: a SIGTERM must let trials finish
// (drain), not kill them on the spot.
func (r *Runner) start(trial db.Trial) {
	trialCtx, cancel := context.WithCancelCause(context.Background())
	r.mu.Lock()
	r.running[trial.ID] = cancel
	r.mu.Unlock()
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer func() {
			r.mu.Lock()
			delete(r.running, trial.ID)
			r.mu.Unlock()
			cancel(nil)
		}()
		if err := r.RunTrial(trialCtx, trial); err != nil {
			slog.Error("trial failed to run", "trial", trial.ID, "err", err)
		}
	}()
}

func (r *Runner) runningCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.running)
}

// stop cancels one running trial with a cause; false when it isn't ours.
func (r *Runner) stop(id uuid.UUID, cause error) bool {
	r.mu.Lock()
	cancel, ok := r.running[id]
	r.mu.Unlock()
	if ok {
		cancel(cause)
	}
	return ok
}

// drain waits for running trials, up to DrainTimeout, then stops the rest
// (they are released back to the queue) and waits for them to clean up.
func (r *Runner) drain() error {
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	if n := r.runningCount(); n > 0 {
		slog.Info("draining", "running", n, "timeout", r.Config.DrainTimeout)
	}
	select {
	case <-done:
	case <-time.After(r.Config.DrainTimeout):
		r.mu.Lock()
		for _, cancel := range r.running {
			cancel(errShutdown)
		}
		r.mu.Unlock()
		<-done
	}
	slog.Info("runner stopped", "id", r.Config.RunnerID)
	return nil
}

// ReapOrphans runs at startup: it removes containers labelled with this
// runner's id that no held lease accounts for (left by a crash). Needs
// sandbox labels (step 3).
func (r *Runner) ReapOrphans(ctx context.Context) error {
	return todo.Step(12)
}
