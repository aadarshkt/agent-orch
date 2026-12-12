package swarm

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/experiments"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// Controller advances swarms whose current phase has finished. It runs in
// the API process, one per replica; Advance's row lock keeps replicas from
// stepping on each other.
//
// It works across tenants, so it must run on a connection that isn't
// scoped to one: the API's pool only scopes connections acquired with a
// Principal on the context, and the controller's context has none.
type Controller struct {
	DB       *pgxpool.Pool
	Interval time.Duration
}

// Run steps every Interval until ctx ends.
func (c *Controller) Run(ctx context.Context) {
	interval := c.Interval
	if interval <= 0 {
		interval = 3 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := c.Step(ctx); err != nil && ctx.Err() == nil {
			slog.Error("swarm controller", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Step advances every swarm that is ready, and returns the first error that
// isn't the swarm's own fault (those mark the swarm failed instead).
func (c *Controller) Step(ctx context.Context) error {
	rows, err := c.DB.Query(ctx, `SELECT s.id FROM swarms s
		JOIN experiments e ON e.swarm_id = s.id AND e.swarm_phase = s.phase
		WHERE s.phase IN ('discover', 'verify', 'replay') AND e.status IN ('finished', 'cancelled')
		ORDER BY s.created_at`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	var firstErr error
	for _, id := range ids {
		err := pgx.BeginFunc(ctx, c.DB, func(tx pgx.Tx) error {
			return Advance(ctx, tx, id, time.Now())
		})
		switch {
		case err == nil, errors.Is(err, errSkip):
		case swarmsFault(err):
			// Quota, budget or an invalid generated experiment: retrying
			// won't help, so say why on the swarm and stop it.
			slog.Warn("swarm failed", "swarm", id, "err", err)
			if ferr := pgx.BeginFunc(ctx, c.DB, func(tx pgx.Tx) error {
				return setPhase(ctx, tx, id, PhaseFailed, err.Error(), time.Now())
			}); ferr != nil && firstErr == nil {
				firstErr = ferr
			}
		default:
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func swarmsFault(err error) bool {
	var cfgErr *config.Error
	return errors.Is(err, tenancy.ErrQuotaExceeded) || errors.Is(err, experiments.ErrInvalid) || errors.As(err, &cfgErr)
}
