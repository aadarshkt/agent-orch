package experiments

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

// Submit stores the experiment, its task set and every trial, all in tx.
// BUILD_GUIDE step 2.
//
// Steps: upsert the spec's inline runtimes for the tenant; get or create the
// TaskSet by content hash (same tasks -> same set, so results compare);
// Expand; CheckCanSubmit; insert the trials as queued.
//
// At 100k trials, one INSERT per row is far too slow. Compare a multi-row
// INSERT with tx.CopyFrom (Postgres COPY) and measure the difference; it's a
// good number to know.
func Submit(ctx context.Context, tx pgx.Tx, p tenancy.Principal, spec *config.ExperimentSpec, tasks []config.TaskSpec) (db.Experiment, error) {
	return db.Experiment{}, todo.Step(2)
}

// Cancel cancels queued trials now; running ones get cancel_requested so
// their runner stops them on its next lease renewal. BUILD_GUIDE step 11.
func Cancel(ctx context.Context, tx pgx.Tx, p tenancy.Principal, experimentID uuid.UUID) error {
	return todo.Step(11)
}
