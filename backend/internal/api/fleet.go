package api

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

const (
	// RunnerHeartbeat is how often runners heartbeat (runner.DefaultConfig);
	// one silent for three of them is unhealthy.
	RunnerHeartbeat = 10 * time.Second
	// runnersShownFor hides runners gone for longer than this.
	runnersShownFor = 24 * time.Hour
)

// GET /fleet -> FleetOut: runners (healthy = heartbeat within 3 intervals)
// and the caller's tenant-wide trial counts. Runners are shared
// infrastructure: show capacity, never other tenants' trial details.
func (s *Server) fleet(w http.ResponseWriter, r *http.Request, p tenancy.Principal) error {
	ctx := r.Context()
	rows, err := s.DB.Query(ctx, `SELECT * FROM runners WHERE last_heartbeat_at > $1 ORDER BY id`,
		time.Now().Add(-runnersShownFor))
	if err != nil {
		return err
	}
	runners, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.Runner])
	if err != nil {
		return err
	}
	out := FleetOut{Runners: make([]RunnerOut, len(runners))}
	healthyAfter := time.Now().Add(-3 * RunnerHeartbeat)
	for i, run := range runners {
		out.Runners[i] = RunnerOut{
			ID: run.ID, Host: run.Host, Version: run.Version, Capacity: run.Capacity, Running: run.Running,
			LastHeartbeatAt: run.LastHeartbeatAt, Healthy: run.LastHeartbeatAt.After(healthyAfter),
		}
	}

	counts, err := s.DB.Query(ctx, `SELECT status, count(*) FROM trials WHERE tenant_id = $1 GROUP BY status`, p.TenantID)
	if err != nil {
		return err
	}
	defer counts.Close()
	for counts.Next() {
		var status string
		var n int
		if err := counts.Scan(&status, &n); err != nil {
			return err
		}
		out.Counts.add(status, n)
	}
	if err := counts.Err(); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
