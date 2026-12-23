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
	"encoding/json"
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
	"github.com/aadarshkt/agent-orch/backend/internal/offpeak"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
	"github.com/aadarshkt/agent-orch/backend/internal/storage"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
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
	// OCIRuntime, when set, is the container runtime for every trial on
	// this runner (e.g. "runsc" for gVisor), whatever the experiment asks
	// for: on a host that runs several tenants' code, the operator decides
	// the isolation, not the tenant.
	OCIRuntime string
	// Lease is how long a claim or renewal holds a trial; renewals happen
	// every Lease/3.
	Lease   time.Duration
	Version string
	// OffPeakOnly keeps new trials from starting in Command Code's DeepSeek
	// peak hours (offpeak.EnvVar). Running trials finish; queued ones wait.
	OffPeakOnly bool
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
		Lease:             LeaseDuration,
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
	Artifacts storage.Store      // nil: out/ files are not kept
	Secrets   *tenancy.SecretBox // nil: runtimes that need tenant secrets fail

	mu      sync.Mutex
	running map[uuid.UUID]context.CancelCauseFunc // trial id -> stops its goroutine
	wg      sync.WaitGroup

	heldUntil time.Time // when off-peak-only holding ends; only the claim loop touches it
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
// claiming, keeps renewing the leases of running trials while they finish
// (up to DrainTimeout), releases whatever is still running back to the
// queue, and returns.
func (r *Runner) Run(ctx context.Context) error {
	cfg := r.Config
	if cfg.Lease <= 0 {
		cfg.Lease = LeaseDuration
		r.Config.Lease = LeaseDuration
	}
	// Database work keeps going while draining, after ctx is cancelled.
	bg := context.WithoutCancel(ctx)
	started := time.Now()

	if err := r.ReapOrphans(ctx); err != nil {
		slog.Warn("reap orphaned sandboxes", "err", err)
	}
	if err := r.heartbeat(bg, started, false); err != nil {
		return fmt.Errorf("register runner: %w", err)
	}
	slog.Info("runner started", "id", cfg.RunnerID, "capacity", cfg.Capacity)

	poll := time.NewTicker(cfg.PollInterval)
	defer poll.Stop()
	beat := time.NewTicker(cfg.HeartbeatInterval)
	defer beat.Stop()
	renew := time.NewTicker(cfg.Lease / 3)
	defer renew.Stop()

	var drainDeadline <-chan time.Time
	draining := false
	done := ctx.Done()
	for {
		if !draining {
			if _, err := ReapExpired(bg, r.DB, time.Now()); err != nil {
				slog.Error("reap expired leases", "err", err)
			}
			if err := r.claimAndStart(ctx); err != nil && ctx.Err() == nil {
				slog.Error("claim failed", "err", err)
			}
		} else if r.runningCount() == 0 {
			break
		}
		select {
		case <-done:
			done = nil
			draining = true
			drainDeadline = time.After(cfg.DrainTimeout)
			slog.Info("draining", "running", r.runningCount(), "timeout", cfg.DrainTimeout)
			_ = r.heartbeat(bg, started, true)
		case <-drainDeadline:
			drainDeadline = nil
			r.stopAll(errShutdown)
		case <-beat.C:
			if err := r.heartbeat(bg, started, draining); err != nil {
				slog.Error("heartbeat", "err", err)
			}
		case <-renew.C:
			r.renewLeases(bg)
		case <-poll.C:
		}
	}
	r.wg.Wait()
	if _, err := r.DB.Exec(bg, `DELETE FROM runners WHERE id = $1`, cfg.RunnerID); err != nil {
		slog.Warn("deregister runner", "err", err)
	}
	slog.Info("runner stopped", "id", cfg.RunnerID)
	return nil
}

// heartbeat records that this runner is alive, how full it is, and whether
// it is draining.
func (r *Runner) heartbeat(ctx context.Context, started time.Time, draining bool) error {
	host, _ := os.Hostname()
	labels, _ := json.Marshal(map[string]any{"draining": draining})
	_, err := r.DB.Exec(ctx, `INSERT INTO runners (id, host, version, capacity, running, labels, started_at, last_heartbeat_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now())
		ON CONFLICT (id) DO UPDATE SET host = EXCLUDED.host, version = EXCLUDED.version,
			capacity = EXCLUDED.capacity, running = EXCLUDED.running, labels = EXCLUDED.labels,
			started_at = EXCLUDED.started_at, last_heartbeat_at = now()`,
		r.Config.RunnerID, host, r.Config.Version, r.Config.Capacity, r.runningCount(), json.RawMessage(labels), started)
	return err
}

// renewLeases extends the leases of running trials and stops the ones it
// lost: cancelled ones record a cancelled outcome, taken-over ones just
// stop.
func (r *Runner) renewLeases(ctx context.Context) {
	ids := r.runningIDs()
	if len(ids) == 0 {
		return
	}
	lost, err := Renew(ctx, r.DB, r.Config.RunnerID, ids, time.Now(), r.Config.Lease)
	if err != nil {
		slog.Error("renew leases", "err", err)
		return
	}
	if len(lost) == 0 {
		return
	}
	rows, err := r.DB.Query(ctx, `SELECT id FROM trials WHERE id = ANY($1) AND cancel_requested
		AND lease_owner = $2 AND status IN ('leased', 'running')`, lost, r.Config.RunnerID)
	cancelled := map[uuid.UUID]bool{}
	if err == nil {
		ids, _ := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		for _, id := range ids {
			cancelled[id] = true
		}
	}
	for _, id := range lost {
		if cancelled[id] {
			r.stop(id, errCancelRequested)
		} else {
			slog.Warn("lost a trial's lease; stopping it", "trial", id)
			r.stop(id, errLeaseLost)
		}
	}
}

func (r *Runner) runningIDs() []uuid.UUID {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]uuid.UUID, 0, len(r.running))
	for id := range r.running {
		ids = append(ids, id)
	}
	return ids
}

func (r *Runner) stopAll(cause error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, cancel := range r.running {
		cancel(cause)
	}
}

// claimAndStart claims up to the free capacity and starts a goroutine per
// claimed trial.
func (r *Runner) claimAndStart(ctx context.Context) error {
	free := r.Config.Capacity - r.runningCount()
	if free <= 0 {
		return nil
	}
	if r.Config.OffPeakOnly {
		if until, held := offpeak.HeldUntil(time.Now()); held {
			if !until.Equal(r.heldUntil) {
				r.heldUntil = until
				slog.Info("off-peak only: holding new trials", "until", until.Format("15:04 UTC"))
			}
			return nil
		}
		if !r.heldUntil.IsZero() {
			r.heldUntil = time.Time{}
			slog.Info("off-peak only: starting trials again")
		}
	}
	var claimed []db.Trial
	err := pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		var err error
		claimed, err = Claim(ctx, tx, r.Config.RunnerID, free, time.Now(), r.Config.Lease)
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

// ReapOrphans runs at startup: it removes containers labelled with this
// runner's id that no held lease accounts for (left by a crash). Needs
// sandbox labels (step 3).
//
// Every sandbox this process runs is labelled with its runner id and trial
// id. At startup this process runs nothing, so any container carrying its
// runner id is a leftover. Leases this runner id still holds belong to the
// crashed process: they are expired now, so the reaper requeues them at
// once instead of a lease period later.
func (r *Runner) ReapOrphans(ctx context.Context) error {
	if _, err := r.DB.Exec(ctx, `UPDATE trials SET lease_expires_at = now()
		WHERE lease_owner = $1 AND status IN ('leased', 'running')`, r.Config.RunnerID); err != nil {
		return fmt.Errorf("expire stale leases: %w", err)
	}
	reaper, ok := r.Provider.(sandbox.Reaper)
	if !ok {
		return nil
	}
	found, err := reaper.ListLabelled(ctx, map[string]string{LabelRunner: r.Config.RunnerID})
	if err != nil {
		return err
	}
	r.mu.Lock()
	held := make(map[string]bool, len(r.running))
	for id := range r.running {
		held[id.String()] = true
	}
	r.mu.Unlock()
	var errs []error
	for _, sb := range found {
		if held[sb.Labels[LabelTrial]] {
			continue
		}
		slog.Info("removing orphaned sandbox", "name", sb.Name, "trial", sb.Labels[LabelTrial])
		if err := reaper.Remove(ctx, sb.Name); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
