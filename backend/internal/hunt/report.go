package hunt

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
)

// Report is what a finished hunt found and what it cost.
type Report struct {
	Name     string `json:"name"`
	Findings int    `json:"findings"`
}

// BuildReport summarizes the hunt from its rows.
func BuildReport(ctx context.Context, tx pgx.Tx, h db.Hunt, spec *config.HuntSpec) (Report, error) {
	r := Report{Name: spec.Name}
	err := tx.QueryRow(ctx, `SELECT count(*) FROM findings WHERE hunt_id = $1`, h.ID).Scan(&r.Findings)
	return r, err
}
