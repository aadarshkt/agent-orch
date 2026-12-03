package runner

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
)

func fastConfig(f *fixture) {
	f.runner.Config.PollInterval = 50 * time.Millisecond
	f.runner.Config.HeartbeatInterval = 100 * time.Millisecond
	f.runner.Config.Lease = 900 * time.Millisecond
	f.runner.Config.DrainTimeout = 300 * time.Millisecond
}

// waitFor polls cond until it holds or fails the test.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (f *fixture) status(t *testing.T) string {
	var s string
	_ = f.pool.QueryRow(context.Background(), `SELECT status FROM trials LIMIT 1`).Scan(&s)
	return s
}

func (f *fixture) runInBackground() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = f.runner.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

func TestRunLoopRunsTrialsAndHeartbeats(t *testing.T) {
	f := setup(t, &fakeProvider{})
	fastConfig(f)
	stop := f.runInBackground()
	waitFor(t, "the trial to succeed", func() bool { return f.status(t) == "succeeded" })
	var runners int
	_ = f.pool.QueryRow(context.Background(), `SELECT count(*) FROM runners WHERE id = 'r1'`).Scan(&runners)
	if runners != 1 {
		t.Fatal("a running runner must have a heartbeat row")
	}
	stop()
	_ = f.pool.QueryRow(context.Background(), `SELECT count(*) FROM runners WHERE id = 'r1'`).Scan(&runners)
	if runners != 0 {
		t.Fatal("a cleanly stopped runner removes its row")
	}
}

func TestCancelRequestStopsARunningTrial(t *testing.T) {
	f := setup(t, &fakeProvider{agentBlocks: true})
	fastConfig(f)
	stop := f.runInBackground()
	defer stop()
	waitFor(t, "the trial to run", func() bool { return f.status(t) == "running" })
	if _, err := f.pool.Exec(context.Background(), `UPDATE trials SET cancel_requested = true`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the trial to be cancelled", func() bool { return f.status(t) == "cancelled" })
}

func TestDrainReleasesTrialsThatDontFinish(t *testing.T) {
	f := setup(t, &fakeProvider{agentBlocks: true})
	fastConfig(f)
	stop := f.runInBackground()
	waitFor(t, "the trial to run", func() bool { return f.status(t) == "running" })
	stop() // SIGTERM: drain for 300ms, then release
	if s := f.status(t); s != "queued" {
		t.Fatalf("status after drain = %s, want queued", s)
	}
}

type reapingProvider struct {
	*fakeProvider
	mu      sync.Mutex
	listed  map[string]string
	removed []string
}

func (p *reapingProvider) ListLabelled(_ context.Context, labels map[string]string) ([]sandbox.Labelled, error) {
	var out []sandbox.Labelled
	for name, trial := range p.listed {
		out = append(out, sandbox.Labelled{Name: name, Labels: map[string]string{LabelRunner: labels[LabelRunner], LabelTrial: trial}})
	}
	return out, nil
}

func (p *reapingProvider) Remove(_ context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.removed = append(p.removed, name)
	return nil
}

func TestReapOrphansRemovesLeftoversAndExpiresStaleLeases(t *testing.T) {
	prov := &reapingProvider{fakeProvider: &fakeProvider{}, listed: map[string]string{
		"agent-orch-a": uuid.NewString(), "agent-orch-b": uuid.NewString(),
	}}
	f := setup(t, prov.fakeProvider)
	f.runner.Provider = prov
	trial := f.claimOne(t) // held by r1 when "it crashed"
	if err := f.runner.ReapOrphans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(prov.removed) != 2 {
		t.Fatalf("removed %v", prov.removed)
	}
	got := f.trial(t, trial.ID)
	if got.LeaseExpiresAt == nil || got.LeaseExpiresAt.After(time.Now()) {
		t.Fatal("the crashed process's lease must be expired so the reaper requeues it now")
	}
}
