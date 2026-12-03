package experiments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// Submit stores the experiment, its task set and every trial, all in tx.
// BUILD_GUIDE step 2.
//
// Steps: upsert the spec's inline runtimes for the tenant; get or create the
// TaskSet by content hash (same tasks -> same set, so results compare);
// Expand; CheckCanSubmit; insert the trials as queued.
//
// The trials go in with one INSERT ... SELECT FROM unnest(arrays), one array
// per column: a single statement and round trip however many trials there
// are. (COPY would be faster still, but Postgres refuses COPY FROM into a
// table under row-level security, which the API runs with.) Each trial's
// queued_at is staggered by a microsecond in plan order, so the claim order
// (priority, queued_at) follows the expansion order.
func Submit(ctx context.Context, tx pgx.Tx, p tenancy.Principal, spec *config.ExperimentSpec, tasks []config.TaskSpec) (db.Experiment, error) {
	if len(tasks) == 0 {
		return db.Experiment{}, fmt.Errorf("%w: the experiment has no tasks", ErrInvalid)
	}
	tasks = append([]config.TaskSpec(nil), tasks...)
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
	for i := 1; i < len(tasks); i++ {
		if tasks[i].ID == tasks[i-1].ID {
			return db.Experiment{}, fmt.Errorf("%w: duplicate task id %q", ErrInvalid, tasks[i].ID)
		}
	}

	if err := upsertRuntimes(ctx, tx, p.TenantID, spec.Runtimes); err != nil {
		return db.Experiment{}, err
	}
	runtimes, err := savedRuntimes(ctx, tx, p.TenantID)
	if err != nil {
		return db.Experiment{}, err
	}
	taskSetID, taskIDs, err := taskSet(ctx, tx, p.TenantID, taskSetName(spec), tasks)
	if err != nil {
		return db.Experiment{}, err
	}

	plans, err := Expand(spec, tasks, runtimes)
	if err != nil {
		return db.Experiment{}, err
	}
	estimate := 0.0
	if spec.Budget.PerTrialUSD != nil {
		estimate = *spec.Budget.PerTrialUSD * float64(len(plans))
	}
	if err := tenancy.CheckCanSubmit(ctx, tx, p.TenantID, len(plans), estimate); err != nil {
		return db.Experiment{}, err
	}

	specJSON, err := json.Marshal(spec)
	if err != nil {
		return db.Experiment{}, err
	}
	rows, err := tx.Query(ctx, `INSERT INTO experiments (tenant_id, name, spec, spec_hash, task_set_id, created_by)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING *`,
		p.TenantID, spec.Name, specJSON, HashJSON(json.RawMessage(specJSON)), taskSetID, p.UserID)
	if err != nil {
		return db.Experiment{}, err
	}
	exp, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Experiment])
	if err != nil {
		return db.Experiment{}, fmt.Errorf("insert experiment: %w", err)
	}

	byID := make(map[string]config.TaskSpec, len(tasks))
	for _, t := range tasks {
		byID[t.ID] = t
	}
	if err := insertTrials(ctx, tx, p, exp.ID, spec.Limits.MaxAttempts, plans, byID, taskIDs); err != nil {
		return db.Experiment{}, fmt.Errorf("insert trials: %w", err)
	}
	return exp, nil
}

// insertTrials bulk-inserts the plans as queued trials; the other columns
// take their defaults (status 'queued', attempts 0, ...).
func insertTrials(ctx context.Context, tx pgx.Tx, p tenancy.Principal, experimentID uuid.UUID, maxAttempts int,
	plans []TrialPlan, tasks map[string]config.TaskSpec, taskIDs map[string]uuid.UUID) error {
	n := len(plans)
	var (
		taskCol        = make([]uuid.UUID, n)
		agentCol       = make([]string, n)
		runtimeCol     = make([]string, n)
		modelCol       = make([]string, n)
		seedCol        = make([]int32, n)
		fingerprintCol = make([]string, n)
		planCol        = make([]string, n)
		queuedCol      = make([]time.Time, n)
	)
	base := time.Now().UTC()
	for i, plan := range plans {
		planJSON, err := json.Marshal(plan)
		if err != nil {
			return err
		}
		taskCol[i] = taskIDs[plan.TaskID]
		agentCol[i] = plan.AgentName
		runtimeCol[i] = plan.Runtime.Name
		modelCol[i] = plan.Model
		seedCol[i] = int32(plan.Seed)
		fingerprintCol[i] = Fingerprint(plan, tasks[plan.TaskID])
		planCol[i] = string(planJSON)
		queuedCol[i] = base.Add(time.Duration(i) * time.Microsecond)
	}
	_, err := tx.Exec(ctx, `INSERT INTO trials (tenant_id, experiment_id, max_attempts,
			task_id, agent_name, runtime_name, model, seed, fingerprint, plan, queued_at)
		SELECT $1, $2, $3, t.task_id, t.agent_name, t.runtime_name, t.model, t.seed, t.fingerprint, t.plan::jsonb, t.queued_at
		FROM unnest($4::uuid[], $5::text[], $6::text[], $7::text[], $8::int[], $9::text[], $10::text[], $11::timestamptz[])
			AS t(task_id, agent_name, runtime_name, model, seed, fingerprint, plan, queued_at)`,
		p.TenantID, experimentID, maxAttempts,
		taskCol, agentCol, runtimeCol, modelCol, seedCol, fingerprintCol, planCol, queuedCol)
	return err
}

// upsertRuntimes saves the spec's inline runtimes as the tenant's, so a
// later experiment can name them without redeclaring them. A changed spec
// forgets the resolved image digest.
func upsertRuntimes(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, runtimes []config.RuntimeSpec) error {
	for _, rt := range runtimes {
		spec, err := json.Marshal(rt)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO runtimes (tenant_id, name, spec) VALUES ($1, $2, $3)
			ON CONFLICT (tenant_id, name) DO UPDATE SET spec = EXCLUDED.spec,
				image_digest = CASE WHEN runtimes.spec = EXCLUDED.spec THEN runtimes.image_digest END`,
			tenantID, rt.Name, spec)
		if err != nil {
			return fmt.Errorf("save runtime %q: %w", rt.Name, err)
		}
	}
	return nil
}

func savedRuntimes(ctx context.Context, q db.DBTX, tenantID uuid.UUID) (map[string]config.RuntimeSpec, error) {
	rows, err := q.Query(ctx, `SELECT name, spec FROM runtimes WHERE tenant_id = $1`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]config.RuntimeSpec{}
	for rows.Next() {
		var name string
		var raw []byte
		if err := rows.Scan(&name, &raw); err != nil {
			return nil, err
		}
		var rt config.RuntimeSpec
		if err := json.Unmarshal(raw, &rt); err != nil {
			return nil, fmt.Errorf("saved runtime %q: %w", name, err)
		}
		out[name] = rt
	}
	return out, rows.Err()
}

// taskSetName names the set after where its tasks came from, so the same
// task directory used by two experiments lands in the same set.
func taskSetName(spec *config.ExperimentSpec) string {
	if spec.Tasks.Source != "inline" && spec.Tasks.Path != "" {
		return filepath.Base(filepath.Clean(spec.Tasks.Path))
	}
	return spec.Name
}

// taskSet gets or creates the task set holding exactly these tasks (its
// version is a hash of their contents) and returns its id and each task's
// row id by external id.
func taskSet(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, name string, tasks []config.TaskSpec) (uuid.UUID, map[string]uuid.UUID, error) {
	hashes := make([]string, len(tasks))
	specs := make([]string, len(tasks))
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		canon := canonicalTask(t)
		raw, err := json.Marshal(canon)
		if err != nil {
			return uuid.Nil, nil, err
		}
		ids[i], specs[i], hashes[i] = t.ID, string(raw), HashJSON(canon)
	}
	// tasks is sorted by id, so the version doesn't depend on file order.
	version := HashJSON(struct {
		IDs    []string `json:"ids"`
		Hashes []string `json:"hashes"`
	}{ids, hashes})

	var setID uuid.UUID
	// DO UPDATE (a no-op) rather than DO NOTHING, so RETURNING gives the id
	// whether the row is new or not.
	err := tx.QueryRow(ctx, `INSERT INTO task_sets (tenant_id, name, version) VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id, name, version) DO UPDATE SET version = EXCLUDED.version
		RETURNING id`, tenantID, name, version).Scan(&setID)
	if err != nil {
		return uuid.Nil, nil, fmt.Errorf("task set: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO tasks (tenant_id, task_set_id, external_id, spec, spec_hash)
		SELECT $1, $2, ext, spec::jsonb, hash
		FROM unnest($3::text[], $4::text[], $5::text[]) AS t(ext, spec, hash)
		ON CONFLICT (task_set_id, external_id) DO NOTHING`,
		tenantID, setID, ids, specs, hashes)
	if err != nil {
		return uuid.Nil, nil, fmt.Errorf("tasks: %w", err)
	}

	rows, err := tx.Query(ctx, `SELECT external_id, id FROM tasks WHERE task_set_id = $1`, setID)
	if err != nil {
		return uuid.Nil, nil, err
	}
	defer rows.Close()
	byExt := make(map[string]uuid.UUID, len(tasks))
	for rows.Next() {
		var ext string
		var id uuid.UUID
		if err := rows.Scan(&ext, &id); err != nil {
			return uuid.Nil, nil, err
		}
		byExt[ext] = id
	}
	if err := rows.Err(); err != nil {
		return uuid.Nil, nil, err
	}
	for _, id := range ids {
		if _, ok := byExt[id]; !ok {
			return uuid.Nil, nil, fmt.Errorf("task %q missing from its task set", id)
		}
	}
	return setID, byExt, nil
}

// canonicalTask normalizes nil vs empty so equal tasks hash equally.
func canonicalTask(t config.TaskSpec) config.TaskSpec {
	t.Setup = orEmpty(t.Setup)
	t.Check = orEmpty(t.Check)
	t.Metadata = orEmptyMap(t.Metadata)
	return t
}

// ErrNotFound is an experiment that doesn't exist or isn't the caller's
// tenant's (the API answers 404 for both).
var ErrNotFound = errors.New("experiment not found")

// Cancel cancels queued trials now; running ones get cancel_requested so
// their runner stops them on its next lease renewal. BUILD_GUIDE step 11.
//
// Cancelling a finished or already-cancelled experiment changes nothing.
func Cancel(ctx context.Context, tx pgx.Tx, p tenancy.Principal, experimentID uuid.UUID) error {
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM experiments WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
		experimentID, p.TenantID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if status == "finished" || status == "cancelled" {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE trials SET status = 'cancelled', finished_at = now(),
		error = 'the experiment was cancelled'
		WHERE experiment_id = $1 AND status = 'queued'`, experimentID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE trials SET cancel_requested = true
		WHERE experiment_id = $1 AND status IN ('leased', 'running')`, experimentID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE experiments SET status = 'cancelled', finished_at = now() WHERE id = $1`, experimentID)
	return err
}
