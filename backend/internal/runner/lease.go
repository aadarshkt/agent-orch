package runner

// Trial leases: how runners take work without stepping on each other.
//
// A runner claims queued trials with SELECT ... FOR UPDATE SKIP LOCKED, sets
// lease_owner and lease_expires_at, and must renew before the lease runs
// out. If it dies, the reaper sees the expired lease and requeues the trial
// (an infra failure, so attempts counts it against max_attempts).
//
// The spec tests for this file run against Postgres (spec/m4_lease_test.go
// needs TEST_DATABASE_URL). BUILD_GUIDE steps 5 and 11.

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// LeaseDuration is how long a claim or renewal holds a trial.
const LeaseDuration = 60 * time.Second

// Claim leases up to limit queued trials to runnerID.
//
// Requirements (each has a spec test):
//   - two runners claiming at once never get the same trial;
//   - a tenant never exceeds tenants.max_concurrent_trials leased+running;
//   - fair across tenants: one tenant's 100k queued trials must not starve
//     another tenant's 1 (hint: a window function ranking each tenant's
//     queued trials, then ordering by that rank);
//   - within a tenant: higher priority first, then oldest queued_at;
//   - claimed trials get status=leased, attempts+1, lease fields set.
func Claim(ctx context.Context, q db.DBTX, runnerID string, limit int, now time.Time, lease time.Duration) ([]db.Trial, error) {
	return nil, todo.Step(5)
}

// Renew extends the leases runnerID still holds. It returns the ids it has
// LOST (reaped, or cancel_requested) so the runner stops those sandboxes.
func Renew(ctx context.Context, q db.DBTX, runnerID string, trialIDs []uuid.UUID, now time.Time, lease time.Duration) ([]uuid.UUID, error) {
	return nil, todo.Step(11)
}

// Complete records a final outcome, only if runnerID still holds the lease.
//
// It returns false when it doesn't: the trial was reaped and maybe re-run
// elsewhere, so this late result must be dropped, not written over the new
// attempt (the classic zombie-worker bug).
func Complete(ctx context.Context, q db.DBTX, runnerID string, trialID uuid.UUID, outcome Outcome, now time.Time) (bool, error) {
	return false, todo.Step(5)
}

// ReapExpired requeues trials whose lease expired, and fails them (infra)
// when they are out of attempts. Safe to run from every runner at once.
// It returns how many rows it touched.
func ReapExpired(ctx context.Context, q db.DBTX, now time.Time) (int64, error) {
	return 0, todo.Step(11)
}
