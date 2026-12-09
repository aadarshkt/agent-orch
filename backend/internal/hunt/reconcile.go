package hunt

// The reconciler moves hunts through their phases. Each tick it looks at
// every active hunt and, if the experiment the hunt is waiting on has
// finished, takes the next step:
//
//	hunting, hunt experiment finished    ingest findings, dedup into issues,
//	                                     queue the verify experiment
//	verifying, verify experiment finished  record verdicts, build the report
//
// Each step is one transaction holding the hunt's row lock, with the phase
// change and every side effect (rows, the queued experiment) inside it. So
// a crash mid-step leaves nothing half done, and two reconcilers (two API
// processes) can't both take the same step: the second one skips a locked
// hunt, and on its next tick finds the phase already moved on.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/experiments"
)

// DefaultInterval is how often the reconciler looks at active hunts.
const DefaultInterval = 2 * time.Second

type Reconciler struct {
	// DB must bypass row-level security (the table owner): a reconciler
	// works across tenants.
	DB       *pgxpool.Pool
	Interval time.Duration
}

// Run ticks until ctx is done. Errors are logged, not returned: one bad
// hunt must not stop the others.
func (r *Reconciler) Run(ctx context.Context) {
	interval := r.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := r.Tick(ctx); err != nil && ctx.Err() == nil {
			slog.Error("hunt reconciler", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Tick advances every active hunt that can move, and returns how many did.
func (r *Reconciler) Tick(ctx context.Context) (int, error) {
	rows, err := r.DB.Query(ctx, `SELECT id FROM hunts WHERE phase IN ($1, $2) ORDER BY created_at`,
		PhaseHunting, PhaseVerifying)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return 0, err
	}
	moved := 0
	var errs []error
	for _, id := range ids {
		ok, err := r.Advance(ctx, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("hunt %s: %w", id, err))
		}
		if ok {
			moved++
		}
	}
	return moved, errors.Join(errs...)
}

// permanentError is a step that will fail the same way every time (a spec
// the platform can no longer expand, say): the hunt fails rather than
// retrying forever. Anything else (the database went away) is retried on
// the next tick.
type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

func permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err}
}

// Advance takes the hunt's next step if it can, and reports whether it did.
func (r *Reconciler) Advance(ctx context.Context, id uuid.UUID) (bool, error) {
	var moved bool
	err := pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT * FROM hunts WHERE id = $1 FOR UPDATE SKIP LOCKED`, id)
		if err != nil {
			return err
		}
		h, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[db.Hunt])
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // another reconciler holds it
		}
		if err != nil {
			return err
		}
		moved, err = advance(ctx, tx, h)
		return err
	})
	var perm *permanentError
	if errors.As(err, &perm) {
		_, failErr := r.DB.Exec(ctx, `UPDATE hunts SET phase = $2, error = $3, updated_at = now(), finished_at = now()
			WHERE id = $1 AND phase IN ($4, $5)`, id, PhaseFailed, perm.Error(), PhaseHunting, PhaseVerifying)
		return true, errors.Join(err, failErr)
	}
	return moved, err
}

func advance(ctx context.Context, tx pgx.Tx, h db.Hunt) (bool, error) {
	var waitingOn *uuid.UUID
	switch h.Phase {
	case PhaseHunting:
		waitingOn = h.HuntExperimentID
	case PhaseVerifying:
		waitingOn = h.VerifyExperimentID
	default:
		return false, nil
	}
	if waitingOn == nil {
		return false, permanent(fmt.Errorf("phase %s has no experiment", h.Phase))
	}
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM experiments WHERE id = $1`, *waitingOn).Scan(&status); err != nil {
		return false, err
	}
	switch status {
	case "queued", "running":
		return false, nil
	case "cancelled":
		return true, setPhase(ctx, tx, h.ID, PhaseCancelled, true)
	}

	var spec config.HuntSpec
	if err := json.Unmarshal(h.Spec, &spec); err != nil {
		return false, permanent(fmt.Errorf("hunt spec: %w", err))
	}
	if h.Phase == PhaseHunting {
		return true, afterHunt(ctx, tx, h, &spec)
	}
	return true, afterVerify(ctx, tx, h, &spec)
}

// afterHunt ingests the hunters' findings, dedups them into issues and
// queues the verify experiment for as many issues as the verify budget
// pays for, best-ranked first. With nothing to verify the hunt is done.
func afterHunt(ctx context.Context, tx pgx.Tx, h db.Hunt, spec *config.HuntSpec) error {
	if _, err := ingest(ctx, tx, h); err != nil {
		return fmt.Errorf("ingest: %w", err)
	}
	issues, err := storeIssues(ctx, tx, h)
	if err != nil {
		return fmt.Errorf("dedup: %w", err)
	}
	limit := spec.MaxVerified()
	var verify []VerifyIssue
	var skipped []uuid.UUID
	for _, issue := range issues {
		if limit >= 0 && len(verify) >= limit {
			skipped = append(skipped, issue.ID)
			continue
		}
		var f Finding
		if err := json.Unmarshal(issue.Representative, &f); err != nil {
			return permanent(fmt.Errorf("issue %d: %w", issue.Ordinal, err))
		}
		verify = append(verify, VerifyIssue{Ordinal: issue.Ordinal, Finding: f})
	}
	if len(skipped) > 0 {
		_, err := tx.Exec(ctx, `UPDATE issues SET status = 'skipped',
			verdict = '{"reason": "over the verify budget"}' WHERE id = ANY($1)`, skipped)
		if err != nil {
			return err
		}
	}
	if len(verify) == 0 {
		return finish(ctx, tx, h, spec)
	}

	exp, tasks, err := VerifyExperiment(spec, verify)
	if err != nil {
		return permanent(fmt.Errorf("verify experiment: %w", err))
	}
	created, err := experiments.Submit(ctx, tx, principalFor(h), exp, tasks)
	if err != nil {
		if errors.Is(err, experiments.ErrInvalid) {
			err = permanent(err)
		}
		return fmt.Errorf("submit verify experiment: %w", err)
	}
	for _, v := range verify {
		_, err := tx.Exec(ctx, `UPDATE issues SET status = 'verifying', verify_task = $3
			WHERE hunt_id = $1 AND ordinal = $2`, h.ID, v.Ordinal, VerifyTaskID(v.Ordinal))
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE hunts SET phase = $2, verify_experiment_id = $3, updated_at = now() WHERE id = $1`,
		h.ID, PhaseVerifying, created.ID)
	return err
}

// afterVerify records each verified issue's verdict from its verify
// trial's PoC grade, then finishes the hunt.
func afterVerify(ctx context.Context, tx pgx.Tx, h db.Hunt, spec *config.HuntSpec) error {
	if err := recordVerdicts(ctx, tx, h, spec); err != nil {
		return fmt.Errorf("verdicts: %w", err)
	}
	return finish(ctx, tx, h, spec)
}

// recordVerdicts maps each verify trial's PoC grade onto its issue:
//
//	grade confirmed / rejected / unverifiable  -> the same status
//	no grade (the trial failed before grading) -> unverifiable, with the
//	                                              trial's failure kind as
//	                                              the cause
//
// and, for a benchmark, sets benchmark_match: proved when the PoC fired on
// the vulnerable build and never on the fix, located when the issue sits
// where the known bug is, none otherwise.
func recordVerdicts(ctx context.Context, tx pgx.Tx, h db.Hunt, spec *config.HuntSpec) error {
	rows, err := tx.Query(ctx, `SELECT k.external_id, t.id, t.status, coalesce(t.failure_kind, ''), coalesce(t.error, ''),
			g.details
		FROM trials t
		JOIN tasks k ON k.id = t.task_id
		LEFT JOIN grades g ON g.trial_id = t.id AND g.grader = $2
		WHERE t.experiment_id = $1`, *h.VerifyExperimentID, PoCGrader)
	if err != nil {
		return err
	}
	type verdict struct {
		trialID uuid.UUID
		status  string
		details map[string]any
	}
	byTask := map[string]verdict{}
	for rows.Next() {
		var task, trialStatus, failureKind, trialErr string
		var trialID uuid.UUID
		var raw []byte
		if err := rows.Scan(&task, &trialID, &trialStatus, &failureKind, &trialErr, &raw); err != nil {
			rows.Close()
			return err
		}
		v := verdict{trialID: trialID, details: map[string]any{}}
		if raw != nil {
			_ = json.Unmarshal(raw, &v.details)
		}
		v.status, _ = v.details["status"].(string)
		if v.status == "" {
			// No usable grade: the trial never got to grading.
			v.status = "unverifiable"
			cause := failureKind
			if cause == "" {
				cause = "infra"
			}
			v.details["status"], v.details["cause"] = v.status, cause
			if v.details["reason"] == nil {
				v.details["reason"] = fmt.Sprintf("the verify trial ended %s before its PoC was graded: %s", trialStatus, trialErr)
			}
		}
		byTask[task] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}

	issues, err := huntIssues(ctx, tx, h.ID)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if issue.VerifyTask == nil || issue.Status != "verifying" {
			// Not verified (over budget): it can still be where the bug is.
			if spec.Benchmark != nil && located(ctx, tx, issue, spec.Benchmark) {
				if _, err := tx.Exec(ctx, `UPDATE issues SET benchmark_match = 'located' WHERE id = $1`, issue.ID); err != nil {
					return err
				}
			}
			continue
		}
		v, ok := byTask[*issue.VerifyTask]
		if !ok {
			v = verdict{status: "unverifiable", details: map[string]any{
				"status": "unverifiable", "cause": "infra", "reason": "no verify trial for this issue"}}
		}
		match := "none"
		if spec.Benchmark != nil {
			if located(ctx, tx, issue, spec.Benchmark) {
				match = "located"
			}
			if v.status == "confirmed" && v.details["proved"] == true {
				match = "proved"
			}
		}
		raw, err := json.Marshal(v.details)
		if err != nil {
			return err
		}
		var trialID *uuid.UUID
		if v.trialID != uuid.Nil {
			trialID = &v.trialID
		}
		_, err = tx.Exec(ctx, `UPDATE issues SET status = $2, verdict = $3, verify_trial_id = $4, benchmark_match = $5
			WHERE id = $1`, issue.ID, v.status, raw, trialID, match)
		if err != nil {
			return err
		}
	}
	return nil
}

// located reports whether an issue sits where the benchmark's bug is: the
// same file, and the same function when the benchmark names one (any of the
// issue's findings may name it).
func located(ctx context.Context, tx pgx.Tx, issue db.Issue, b *config.HuntBenchmark) bool {
	for _, loc := range b.Locations {
		if loc.File != issue.File {
			continue
		}
		if loc.Function == "" {
			return true
		}
		var n int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM findings WHERE issue_id = $1 AND function = $2`,
			issue.ID, loc.Function).Scan(&n)
		if err == nil && n > 0 {
			return true
		}
	}
	return false
}

// finish builds the report and marks the hunt done.
func finish(ctx context.Context, tx pgx.Tx, h db.Hunt, spec *config.HuntSpec) error {
	report, err := BuildReport(ctx, tx, h, spec)
	if err != nil {
		return fmt.Errorf("report: %w", err)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE hunts SET phase = $2, report = $3, updated_at = now(), finished_at = now()
		WHERE id = $1`, h.ID, PhaseDone, raw)
	return err
}

func setPhase(ctx context.Context, tx pgx.Tx, id uuid.UUID, phase string, final bool) error {
	sql := `UPDATE hunts SET phase = $2, updated_at = now() WHERE id = $1`
	if final {
		sql = `UPDATE hunts SET phase = $2, updated_at = now(), finished_at = now() WHERE id = $1`
	}
	_, err := tx.Exec(ctx, sql, id, phase)
	return err
}

// findingsGrade is the part of the findings grader's details ingest reads.
type findingsGrade struct {
	Findings []Finding `json:"findings"`
}

// ingest copies every hunt trial's parsed findings (the findings grader's
// details) into findings rows, and returns how many it stored. Rows are
// keyed by (trial, position), so a repeated ingest stores nothing twice.
func ingest(ctx context.Context, tx pgx.Tx, h db.Hunt) (int, error) {
	rows, err := tx.Query(ctx, `SELECT t.id, g.details FROM trials t
		JOIN grades g ON g.trial_id = t.id AND g.grader = $2
		WHERE t.experiment_id = $1 AND g.passed
		ORDER BY t.queued_at, t.id`, *h.HuntExperimentID, FindingsGrader)
	if err != nil {
		return 0, err
	}
	type graded struct {
		trialID uuid.UUID
		details []byte
	}
	var trials []graded
	for rows.Next() {
		var g graded
		if err := rows.Scan(&g.trialID, &g.details); err != nil {
			rows.Close()
			return 0, err
		}
		trials = append(trials, g)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	stored := 0
	for _, t := range trials {
		var grade findingsGrade
		if err := json.Unmarshal(t.details, &grade); err != nil {
			slog.Warn("unreadable findings grade", "hunt", h.ID, "trial", t.trialID, "err", err)
			continue
		}
		for idx, f := range grade.Findings {
			raw, err := json.Marshal(f)
			if err != nil {
				return stored, err
			}
			tag, err := tx.Exec(ctx, `INSERT INTO findings (tenant_id, hunt_id, trial_id, idx, title, cwe, family,
					file, start_line, end_line, function, severity, confidence, finding)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NULLIF($11, ''), NULLIF($12, ''), $13, $14)
				ON CONFLICT (trial_id, idx) DO NOTHING`,
				h.TenantID, h.ID, t.trialID, idx, f.Title, f.CWE, f.Family,
				f.Location.File, f.Location.StartLine, f.Location.EndLine, f.Location.Function, f.Severity, f.Confidence, raw)
			if err != nil {
				return stored, fmt.Errorf("finding %d of trial %s: %w", idx, t.trialID, err)
			}
			stored += int(tag.RowsAffected())
		}
	}
	return stored, nil
}

// storeIssues dedups the hunt's findings into issues, ranked in
// verification order, and links each finding to its issue. A hunt that
// already has issues keeps them.
func storeIssues(ctx context.Context, tx pgx.Tx, h db.Hunt) ([]db.Issue, error) {
	if existing, err := huntIssues(ctx, tx, h.ID); err != nil || len(existing) > 0 {
		return existing, err
	}
	rows, err := tx.Query(ctx, `SELECT id, trial_id, finding FROM findings WHERE hunt_id = $1
		ORDER BY trial_id, idx`, h.ID)
	if err != nil {
		return nil, err
	}
	var stored []StoredFinding
	for rows.Next() {
		var s StoredFinding
		var raw []byte
		if err := rows.Scan(&s.ID, &s.TrialID, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal(raw, &s.Finding); err != nil {
			rows.Close()
			return nil, fmt.Errorf("finding %s: %w", s.ID, err)
		}
		stored = append(stored, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for ordinal, c := range Dedup(stored, DefaultWindow) {
		rep, err := json.Marshal(stored[c.Representative].Finding)
		if err != nil {
			return nil, err
		}
		var issueID uuid.UUID
		err = tx.QueryRow(ctx, `INSERT INTO issues (tenant_id, hunt_id, ordinal, family, file, start_line, end_line,
				function, severity, representative, finding_count, hunter_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''), $10, $11, $12) RETURNING id`,
			h.TenantID, h.ID, ordinal+1, c.Family, c.File, c.StartLine, c.EndLine, c.Function, c.Severity,
			rep, c.FindingCount, c.HunterCount).Scan(&issueID)
		if err != nil {
			return nil, err
		}
		ids := make([]uuid.UUID, len(c.Members))
		for i, m := range c.Members {
			ids[i] = stored[m].ID
		}
		if _, err := tx.Exec(ctx, `UPDATE findings SET issue_id = $2 WHERE id = ANY($1)`, ids, issueID); err != nil {
			return nil, err
		}
	}
	return huntIssues(ctx, tx, h.ID)
}

func huntIssues(ctx context.Context, q db.DBTX, huntID uuid.UUID) ([]db.Issue, error) {
	rows, err := q.Query(ctx, `SELECT * FROM issues WHERE hunt_id = $1 ORDER BY ordinal`, huntID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[db.Issue])
}
