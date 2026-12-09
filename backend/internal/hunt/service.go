package hunt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/experiments"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// Hunt phases.
const (
	PhaseHunting   = "hunting"
	PhaseVerifying = "verifying"
	PhaseDone      = "done"
	PhaseFailed    = "failed"
	PhaseCancelled = "cancelled"
)

// ErrNotFound is a hunt that doesn't exist or isn't the caller's tenant's.
var ErrNotFound = errors.New("hunt not found")

// Submit stores the hunt and queues its hunt experiment, in tx: a hunt is
// never stored without the experiment that drives it.
func Submit(ctx context.Context, tx pgx.Tx, p tenancy.Principal, spec *config.HuntSpec) (db.Hunt, error) {
	exp, tasks, err := HuntExperiment(spec)
	if err != nil {
		return db.Hunt{}, err
	}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return db.Hunt{}, err
	}
	created, err := experiments.Submit(ctx, tx, p, exp, tasks)
	if err != nil {
		return db.Hunt{}, fmt.Errorf("hunt experiment: %w", err)
	}
	rows, err := tx.Query(ctx, `INSERT INTO hunts (tenant_id, name, spec, hunt_experiment_id, created_by)
		VALUES ($1, $2, $3, $4, $5) RETURNING *`, p.TenantID, spec.Name, specJSON, created.ID, p.UserID)
	if err != nil {
		return db.Hunt{}, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Hunt])
}

// Cancel cancels the hunt's running experiment and the hunt itself. A
// finished hunt stays as it is.
func Cancel(ctx context.Context, tx pgx.Tx, p tenancy.Principal, id uuid.UUID) error {
	h, err := lockHunt(ctx, tx, id, p.TenantID)
	if err != nil {
		return err
	}
	if h.Phase != PhaseHunting && h.Phase != PhaseVerifying {
		return nil
	}
	for _, expID := range []*uuid.UUID{h.HuntExperimentID, h.VerifyExperimentID} {
		if expID != nil {
			if err := experiments.Cancel(ctx, tx, p, *expID); err != nil && !errors.Is(err, experiments.ErrNotFound) {
				return err
			}
		}
	}
	_, err = tx.Exec(ctx, `UPDATE hunts SET phase = $2, updated_at = now(), finished_at = now() WHERE id = $1`,
		id, PhaseCancelled)
	return err
}

// lockHunt loads and locks one hunt of a tenant.
func lockHunt(ctx context.Context, tx pgx.Tx, id, tenantID uuid.UUID) (db.Hunt, error) {
	rows, err := tx.Query(ctx, `SELECT * FROM hunts WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, id, tenantID)
	if err != nil {
		return db.Hunt{}, err
	}
	h, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Hunt])
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Hunt{}, ErrNotFound
	}
	return h, err
}

// principalFor is who a hunt's later experiments are submitted as: its
// creator, in its tenant.
func principalFor(h db.Hunt) tenancy.Principal {
	return tenancy.Principal{TenantID: h.TenantID, UserID: h.CreatedBy, Role: "member"}
}
