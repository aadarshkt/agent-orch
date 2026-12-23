package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/experiments"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

// ErrNotFound is a swarm that doesn't exist or isn't the caller's tenant's.
var ErrNotFound = errors.New("swarm not found")

// Create stores the swarm and submits its discovery experiment, all in tx.
func Create(ctx context.Context, tx pgx.Tx, p tenancy.Principal, spec *config.SwarmSpec) (db.Swarm, error) {
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return db.Swarm{}, err
	}
	rows, err := tx.Query(ctx, `INSERT INTO swarms (tenant_id, name, spec, created_by)
		VALUES ($1, $2, $3, $4) RETURNING *`, p.TenantID, spec.Name, specJSON, p.UserID)
	if err != nil {
		return db.Swarm{}, err
	}
	sw, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Swarm])
	if err != nil {
		return db.Swarm{}, fmt.Errorf("insert swarm: %w", err)
	}
	exp, tasks, err := DiscoverExperiment(spec)
	if err != nil {
		return db.Swarm{}, err
	}
	if _, err := submitPhase(ctx, tx, p, sw.ID, PhaseDiscover, exp, tasks); err != nil {
		return db.Swarm{}, err
	}
	return sw, nil
}

// submitPhase submits a phase's experiment and ties it to the swarm.
func submitPhase(ctx context.Context, tx pgx.Tx, p tenancy.Principal, swarmID uuid.UUID, phase string,
	spec *config.ExperimentSpec, tasks []config.TaskSpec) (db.Experiment, error) {
	exp, err := experiments.Submit(ctx, tx, p, spec, tasks)
	if err != nil {
		return db.Experiment{}, err
	}
	_, err = tx.Exec(ctx, `UPDATE experiments SET swarm_id = $2, swarm_phase = $3 WHERE id = $1`, exp.ID, swarmID, phase)
	return exp, err
}

// Cancel cancels the running phase's experiment and the swarm. Cancelling a
// finished swarm changes nothing.
func Cancel(ctx context.Context, tx pgx.Tx, p tenancy.Principal, swarmID uuid.UUID) error {
	var phase string
	err := tx.QueryRow(ctx, `SELECT phase FROM swarms WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
		swarmID, p.TenantID).Scan(&phase)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil || !Active(phase) {
		return err
	}
	var expID uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM experiments WHERE swarm_id = $1 AND swarm_phase = $2`, swarmID, phase).Scan(&expID)
	switch {
	case err == nil:
		if err := experiments.Cancel(ctx, tx, p, expID); err != nil {
			return err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE swarms SET phase = 'cancelled', finished_at = now() WHERE id = $1`, swarmID)
	return err
}

// ── the runner's side ───────────────────────────────────────────────────

// Outputs is what a swarm trial left behind that the swarm keeps: read from
// the workspace before it is deleted, written in the trial's completion
// transaction (so a runner that lost its lease writes none of it).
type Outputs struct {
	Phase    string
	SwarmID  uuid.UUID
	Scope    string
	Findings []Finding
	PoC      map[string]string // verify: out/poc/** by relative path
}

// PhaseOf says which swarm phase an experiment runs ("" for an ordinary
// experiment).
func PhaseOf(ctx context.Context, q db.DBTX, experimentID uuid.UUID) (uuid.UUID, string, error) {
	var swarmID *uuid.UUID
	var phase *string
	err := q.QueryRow(ctx, `SELECT swarm_id, swarm_phase FROM experiments WHERE id = $1`, experimentID).Scan(&swarmID, &phase)
	if err != nil || swarmID == nil || phase == nil {
		return uuid.Nil, "", err
	}
	return *swarmID, *phase, nil
}

// Collect reads a finished trial's swarm outputs from its workspace. collect
// is the sandbox's Collect (workspace-relative globs to host paths, links
// that leave the workspace dropped); workspace is the sandbox's directory.
//
// The returned warning describes anything that was dropped (malformed
// findings, oversized PoC files); it is for the trial's trace, not a failure.
func Collect(phase string, swarmID uuid.UUID, scope, workspace string, collect func([]string) ([]string, error)) (*Outputs, string) {
	out := &Outputs{Phase: phase, SwarmID: swarmID, Scope: scope}
	switch phase {
	case PhaseDiscover:
		paths, err := collect([]string{FindingsFile})
		if err != nil {
			return out, "findings: " + err.Error()
		}
		if len(paths) == 0 {
			return out, "the agent wrote no " + FindingsFile
		}
		raw, err := readCapped(paths[0], MaxFindingsBytes)
		if err != nil {
			return out, "findings: " + err.Error()
		}
		findings, perr := ParseFindings(raw)
		out.Findings = findings
		if perr != nil {
			return out, perr.Error()
		}
	case PhaseVerify:
		paths, err := collect([]string{PoCDir + "/**"})
		if err != nil {
			return out, "poc: " + err.Error()
		}
		root := filepath.Join(workspace, filepath.FromSlash(PoCDir))
		files := map[string]string{}
		total := 0
		var dropped []string
		for _, p := range paths {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				continue
			}
			rel = filepath.ToSlash(rel)
			raw, err := readCapped(p, MaxPoCFileBytes)
			if err != nil || len(files) >= MaxPoCFiles || total+len(raw) > MaxPoCTotalBytes {
				dropped = append(dropped, rel)
				continue
			}
			files[rel] = string(raw)
			total += len(raw)
		}
		if len(files) > 0 {
			out.PoC = files
		}
		switch {
		case len(dropped) > 0:
			return out, fmt.Sprintf("poc: dropped %v (too large or too many files)", dropped)
		case files[PoCScript] == "":
			return out, "the agent wrote no " + PoCDir + "/" + PoCScript
		}
	}
	return out, ""
}

func readCapped(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s is %d bytes; the limit is %d", filepath.Base(path), info.Size(), limit)
	}
	return os.ReadFile(path)
}

// RecordOutputs stores a trial's outputs, in its completion transaction.
func RecordOutputs(ctx context.Context, tx pgx.Tx, trial db.Trial, out *Outputs) error {
	if out == nil {
		return nil
	}
	switch out.Phase {
	case PhaseDiscover:
		// A retried attempt replaces what an earlier one recorded.
		if _, err := tx.Exec(ctx, `DELETE FROM findings WHERE trial_id = $1`, trial.ID); err != nil {
			return err
		}
		for _, f := range out.Findings {
			_, err := tx.Exec(ctx, `INSERT INTO findings (tenant_id, swarm_id, trial_id, scope, title, cwe, severity,
					file, line_start, line_end, description, evidence, poc_hint)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
				trial.TenantID, out.SwarmID, trial.ID, out.Scope, f.Title, f.CWE, f.Severity,
				f.File, f.LineStart, f.LineEnd, f.Description, f.Evidence, f.PoCHint)
			if err != nil {
				return fmt.Errorf("finding: %w", err)
			}
		}
	case PhaseVerify:
		var poc any // NULL when the agent left nothing
		if out.PoC != nil {
			raw, err := json.Marshal(out.PoC)
			if err != nil {
				return err
			}
			poc = json.RawMessage(raw)
		}
		_, err := tx.Exec(ctx, `UPDATE finding_groups SET poc = $3 WHERE verify_trial_id = $1 AND tenant_id = $2`,
			trial.ID, trial.TenantID, poc)
		return err
	}
	return nil
}

// ── the controller's side ───────────────────────────────────────────────

// errSkip means the swarm isn't ready (or another controller has it).
var errSkip = errors.New("not ready")

// Advance moves one swarm to its next phase if its current phase's
// experiment has finished. It locks the swarm row, so concurrent
// controllers (one per API replica) never advance the same swarm twice.
func Advance(ctx context.Context, tx pgx.Tx, swarmID uuid.UUID, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT * FROM swarms WHERE id = $1 FOR UPDATE SKIP LOCKED`, swarmID)
	if err != nil {
		return err
	}
	sw, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Swarm])
	if errors.Is(err, pgx.ErrNoRows) {
		return errSkip
	}
	if err != nil {
		return err
	}
	if !Active(sw.Phase) {
		return errSkip
	}
	var expStatus string
	err = tx.QueryRow(ctx, `SELECT status FROM experiments WHERE swarm_id = $1 AND swarm_phase = $2`,
		sw.ID, sw.Phase).Scan(&expStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return setPhase(ctx, tx, sw.ID, PhaseFailed, "the "+sw.Phase+" experiment is missing", now)
	}
	if err != nil {
		return err
	}
	switch expStatus {
	case "cancelled":
		return setPhase(ctx, tx, sw.ID, PhaseCancelled, "", now)
	case "finished":
	default:
		return errSkip
	}

	var spec config.SwarmSpec
	if err := json.Unmarshal(sw.Spec, &spec); err != nil {
		return fmt.Errorf("swarm %s spec: %w", sw.ID, err)
	}
	p := tenancy.Principal{TenantID: sw.TenantID, Role: "member", UserID: sw.CreatedBy}
	switch sw.Phase {
	case PhaseDiscover:
		return afterDiscover(ctx, tx, p, sw, &spec, now)
	case PhaseVerify:
		return afterVerify(ctx, tx, p, sw, &spec, now)
	default:
		return afterReplay(ctx, tx, sw, now)
	}
}

func setPhase(ctx context.Context, tx pgx.Tx, id uuid.UUID, phase, msg string, now time.Time) error {
	var errText *string
	if msg != "" {
		errText = &msg
	}
	var finished *time.Time
	if !Active(phase) {
		finished = &now
	}
	_, err := tx.Exec(ctx, `UPDATE swarms SET phase = $2, error = coalesce($3, error), finished_at = $4 WHERE id = $1`,
		id, phase, errText, finished)
	return err
}

// finishEmpty ends a swarm at a phase that leaves nothing more to run. That
// is "done" if any of the phase's trials succeeded. If none did, nothing was
// really looked at, and the swarm failed: "no findings" must never mean
// "every agent crashed".
func finishEmpty(ctx context.Context, tx pgx.Tx, swarmID uuid.UUID, phase string, now time.Time) error {
	var total, succeeded int
	var reason string
	err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE t.status = 'succeeded'),
			coalesce(mode() WITHIN GROUP (ORDER BY t.error) FILTER (WHERE t.status = 'failed'), 'no error recorded')
		FROM trials t JOIN experiments e ON e.id = t.experiment_id
		WHERE e.swarm_id = $1 AND e.swarm_phase = $2`, swarmID, phase).Scan(&total, &succeeded, &reason)
	if err != nil {
		return err
	}
	if succeeded > 0 {
		return setPhase(ctx, tx, swarmID, PhaseDone, "", now)
	}
	return setPhase(ctx, tx, swarmID, PhaseFailed,
		fmt.Sprintf("none of the %d %s trials succeeded; most common error: %s", total, phase, clip(reason, 500)), now)
}

// afterDiscover deduplicates the findings into groups and submits one
// verification trial per group.
func afterDiscover(ctx context.Context, tx pgx.Tx, p tenancy.Principal, sw db.Swarm, spec *config.SwarmSpec, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT * FROM findings WHERE swarm_id = $1 ORDER BY created_at, id`, sw.ID)
	if err != nil {
		return err
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.Finding])
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return finishEmpty(ctx, tx, sw.ID, PhaseDiscover, now)
	}
	items := make([]DedupItem, len(found))
	for i, f := range found {
		items[i] = DedupItem{File: f.File, CWE: f.CWE, Scope: f.Scope, LineStart: f.LineStart, LineEnd: f.LineEnd,
			Detail: len(f.Description) + len(f.Evidence)}
	}
	var verify []VerifyItem
	for _, g := range Dedup(items) {
		c := found[g.Canonical]
		var groupID uuid.UUID
		err := tx.QueryRow(ctx, `INSERT INTO finding_groups (tenant_id, swarm_id, key, title, cwe, severity, file,
				line_start, line_end, description, size)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING id`,
			sw.TenantID, sw.ID, clip(g.Key, 600), c.Title, c.CWE, maxSeverity(found, g.Members), c.File,
			g.LineStart, g.LineEnd, c.Description, len(g.Members)).Scan(&groupID)
		if err != nil {
			return fmt.Errorf("finding group: %w", err)
		}
		ids := make([]uuid.UUID, len(g.Members))
		for i, m := range g.Members {
			ids[i] = found[m].ID
		}
		if _, err := tx.Exec(ctx, `UPDATE findings SET group_id = $1 WHERE id = ANY($2)`, groupID, ids); err != nil {
			return err
		}
		verify = append(verify, VerifyItem{GroupID: groupID, Reports: len(g.Members), Finding: Finding{
			Title: c.Title, CWE: c.CWE, Severity: c.Severity, File: c.File,
			LineStart: g.LineStart, LineEnd: g.LineEnd,
			Description: c.Description, Evidence: c.Evidence, PoCHint: c.PoCHint,
		}})
	}

	exp, tasks, err := VerifyExperiment(spec, verify)
	if err != nil {
		return err
	}
	e, err := submitPhase(ctx, tx, p, sw.ID, PhaseVerify, exp, tasks)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE finding_groups g SET verify_trial_id = t.id
		FROM trials t JOIN tasks k ON k.id = t.task_id
		WHERE t.experiment_id = $1 AND g.swarm_id = $2 AND k.external_id = 'g-' || g.id::text`, e.ID, sw.ID); err != nil {
		return err
	}
	return setPhase(ctx, tx, sw.ID, PhaseVerify, "", now)
}

var severityRank = map[string]int{"": 0, "info": 1, "low": 2, "medium": 3, "high": 4, "critical": 5}

func maxSeverity(found []db.Finding, members []int) string {
	best := ""
	for _, m := range members {
		if severityRank[found[m].Severity] > severityRank[best] {
			best = found[m].Severity
		}
	}
	return best
}

// afterVerify replays every PoC that has a run.sh.
func afterVerify(ctx context.Context, tx pgx.Tx, p tenancy.Principal, sw db.Swarm, spec *config.SwarmSpec, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT id, poc FROM finding_groups
		WHERE swarm_id = $1 AND poc ? $2 ORDER BY created_at, id`, sw.ID, PoCScript)
	if err != nil {
		return err
	}
	var items []ReplayItem
	for rows.Next() {
		var it ReplayItem
		var raw []byte
		if err := rows.Scan(&it.GroupID, &raw); err != nil {
			rows.Close()
			return err
		}
		if err := json.Unmarshal(raw, &it.PoC); err != nil {
			rows.Close()
			return fmt.Errorf("group %s poc: %w", it.GroupID, err)
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(items) == 0 {
		return finishEmpty(ctx, tx, sw.ID, PhaseVerify, now)
	}
	exp, tasks, err := ReplayExperiment(spec, items)
	if err != nil {
		return err
	}
	e, err := submitPhase(ctx, tx, p, sw.ID, PhaseReplay, exp, tasks)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE finding_groups g SET
			vuln_replay_trial_id = coalesce((SELECT t.id FROM trials t JOIN tasks k ON k.id = t.task_id
				WHERE t.experiment_id = $1 AND k.external_id = 'vuln-' || g.id::text), g.vuln_replay_trial_id),
			fixed_replay_trial_id = coalesce((SELECT t.id FROM trials t JOIN tasks k ON k.id = t.task_id
				WHERE t.experiment_id = $1 AND k.external_id = 'fixed-' || g.id::text), g.fixed_replay_trial_id)
		WHERE g.swarm_id = $2`, e.ID, sw.ID); err != nil {
		return err
	}
	return setPhase(ctx, tx, sw.ID, PhaseReplay, "", now)
}

// afterReplay records each group's verdict from its replay grades.
func afterReplay(ctx context.Context, tx pgx.Tx, sw db.Swarm, now time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE finding_groups g SET confirmed = gr.passed
		FROM grades gr WHERE gr.trial_id = g.vuln_replay_trial_id AND gr.grader = $2 AND g.swarm_id = $1`,
		sw.ID, GraderReplay); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE finding_groups g SET fixed_replay_passed = gr.passed
		FROM grades gr WHERE gr.trial_id = g.fixed_replay_trial_id AND gr.grader = $2 AND g.swarm_id = $1`,
		sw.ID, GraderReplay); err != nil {
		return err
	}
	return finishEmpty(ctx, tx, sw.ID, PhaseReplay, now)
}
