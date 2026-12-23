package runner

// One trial end to end. BUILD_GUIDE step 5.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/experiments"
	"github.com/aadarshkt/agent-orch/backend/internal/gitfetch"
	"github.com/aadarshkt/agent-orch/backend/internal/graders"
	"github.com/aadarshkt/agent-orch/backend/internal/sandbox"
	"github.com/aadarshkt/agent-orch/backend/internal/swarm"
	"github.com/aadarshkt/agent-orch/backend/internal/telemetry"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

const (
	// gatewayKeyGrace keeps a gateway key valid a little past the trial's
	// timeout, for the last call of an agent that finishes just in time.
	gatewayKeyGrace = 10 * time.Minute
	// Artifact limits: out/ is the agent's, so it can't be trusted to be
	// small.
	maxArtifacts     = 200
	maxArtifactBytes = 50 << 20
	maxArtifactTotal = 200 << 20
)

// cleanupTimeout bounds each cleanup step (complete, revoke, destroy,
// flush). A variable only so tests can shorten it.
var cleanupTimeout = 2 * time.Minute

// cleanupContext is for one cleanup step, which must run even when the
// trial's context is gone. Make it when the step starts, never earlier: a
// clock started with the trial runs out under any agent slower than it, and
// the trial's results are lost.
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

// trialRun is one RunTrial's state.
type trialRun struct {
	r     *Runner
	trial db.Trial
	seq   atomic.Int64
}

// RunTrial runs one trial end to end. It must ALWAYS reach Complete() and
// destroy the sandbox, whatever fails in between: defer is the whole job.
//
// The returned error is for the runner's log; the trial's own outcome is
// recorded in the database either way.
func (r *Runner) RunTrial(ctx context.Context, trial db.Trial) (err error) {
	t := &trialRun{r: r, trial: trial}
	defer func() {
		cleanupCtx, cancel := cleanupContext(ctx)
		defer cancel()
		if flushErr := r.Sink.Flush(cleanupCtx); flushErr != nil {
			slog.Warn("flush trace", "trial", trial.ID, "err", flushErr)
		}
	}()

	if err := t.startSeq(ctx); err != nil {
		return err
	}
	started := time.Now()
	ok, err := t.markRunning(ctx)
	if err != nil || !ok {
		// Not running: our lease is already gone, so the trial isn't ours
		// to finish.
		return err
	}
	t.status("running", map[string]any{"attempt": trial.Attempts, "runner": r.Config.RunnerID})

	res := t.execute(ctx, started)
	return t.finish(ctx, res)
}

// result is what execute learned.
type result struct {
	exit   Exit
	grades []graders.Result
	files  []artifactFile
	// What a swarm trial left for its swarm (findings, a PoC); nil for an
	// ordinary trial.
	swarm *swarm.Outputs
}

type artifactFile struct {
	name, key string
	size      int64
}

// execute does everything between "running" and the final outcome. Every
// failure becomes part of the result (an Exit with SandboxError) instead of
// an early return, so finish always runs.
func (t *trialRun) execute(ctx context.Context, started time.Time) (res result) {
	r, trial := t.r, t.trial
	fail := func(stage string, err error) result {
		res.exit.SandboxError = fmt.Sprintf("%s: %v", stage, err)
		return res
	}

	task, spec, plan, err := t.load(ctx)
	if err != nil {
		return fail("load trial", err)
	}

	key, err := t.issueGatewayKey(ctx, spec, plan)
	if err != nil {
		return fail("issue gateway key", err)
	}
	defer func() {
		cleanupCtx, cancel := cleanupContext(ctx)
		defer cancel()
		t.revokeGatewayKeys(cleanupCtx)
	}()

	trialDir := filepath.Join(r.Config.WorkspaceRoot, trial.ID.String())
	if err := os.MkdirAll(trialDir, 0o700); err != nil {
		return fail("trial directory", err)
	}
	envFile := filepath.Join(trialDir, "env")
	defer func() {
		_ = os.Remove(envFile)
		if !r.Config.KeepWorkspaces {
			_ = os.RemoveAll(trialDir)
		}
	}()

	network, err := t.network(spec)
	if err != nil {
		return fail("sandbox policy", err)
	}
	opts := sandbox.CreateOptions{
		Workspace: filepath.Join(trialDir, "workspace"),
		Image:     plan.Runtime.Image,
		EnvFile:   envFile,
		NameHint:  "trial-" + trial.ID.String()[:8],
		Network:   network,
		Labels:    map[string]string{LabelTrial: trial.ID.String(), LabelRunner: r.Config.RunnerID},
	}
	if plan.ImageDigest != nil && *plan.ImageDigest != "" {
		opts.Image = *plan.ImageDigest
	}
	if plan.Runtime.Platform != nil {
		opts.Platform = *plan.Runtime.Platform
	}
	if plan.Runtime.CPUs != nil {
		opts.Limits.CPUs = strconv.FormatFloat(*plan.Runtime.CPUs, 'f', -1, 64)
	}
	if plan.Runtime.Memory != nil {
		opts.Limits.Memory = *plan.Runtime.Memory
	}
	if spec.Sandbox.OCIRuntime != nil {
		opts.OCIRuntime = *spec.Sandbox.OCIRuntime
	}
	if r.Config.OCIRuntime != "" {
		opts.OCIRuntime = r.Config.OCIRuntime
	}
	// Create wipes the workspace, so it comes before staging.
	sb, err := r.Provider.Create(opts)
	if err != nil {
		return fail("create sandbox", err)
	}
	defer func() {
		cleanupCtx, cancel := cleanupContext(ctx)
		defer cancel()
		if err := sb.Destroy(cleanupCtx); err != nil {
			slog.Warn("destroy sandbox", "trial", trial.ID, "err", err)
		}
		if !r.Config.KeepWorkspaces {
			if err := sb.Purge(cleanupCtx); err != nil {
				slog.Warn("delete workspace", "trial", trial.ID, "err", err)
			}
		}
	}()

	stageStart := time.Now()
	if err := t.stage(sb, task); err != nil {
		return fail("stage workspace", err)
	}
	runtimeEnv, err := t.runtimeEnv(ctx, plan)
	if err != nil {
		return fail("runtime secrets", err)
	}
	if err := writeEnvFile(envFile, HarnessEnv(r.Config.GatewayURL, key, plan.Model, paramsJSON(plan.Params), runtimeEnv)); err != nil {
		return fail("env file", err)
	}
	stageMS := time.Since(stageStart).Milliseconds()

	timeout := time.Duration(float64(plan.Timeout) * float64(time.Second))
	if len(task.Setup) > 0 {
		setup, err := sb.Run(ctx, task.Setup, timeout, t.logLine("setup"))
		switch {
		case err != nil:
			return t.stopped(ctx, res, "task setup", err)
		case setup.ExitCode != 0:
			return fail("task setup", fmt.Errorf("exited %d", setup.ExitCode))
		}
	}

	var firstOutput atomic.Int64
	runStart := time.Now()
	onOutput := t.logLine("agent")
	out, err := sb.Run(ctx, plan.Runtime.Command, timeout, func(line string) {
		firstOutput.CompareAndSwap(0, time.Since(runStart).Milliseconds()+1)
		onOutput(line)
	})
	t.note("timings", map[string]any{
		"leased_to_running_ms": started.Sub(t.leasedAt()).Milliseconds(),
		"stage_ms":             stageMS,
		"first_output_ms":      firstOutput.Load() - 1,
		"agent_ms":             time.Since(runStart).Milliseconds(),
	})
	switch {
	case errors.Is(err, sandbox.ErrTimeout):
		res.exit.TimedOut = true
	case err != nil:
		return t.stopped(ctx, res, "run agent", err)
	default:
		res.exit.Code = &out.ExitCode
	}
	if spent, budget, err := t.spend(ctx); err == nil && budget.Valid && spent.GreaterThanOrEqual(budget.Decimal) {
		res.exit.BudgetExceeded = true
	}

	// Grade whenever the agent got to run, even past its timeout: what it
	// left behind is still a fact worth recording.
	res.grades = t.grade(ctx, spec, task, sb)
	if ctx.Err() != nil {
		return t.stopped(ctx, res, "grade", context.Cause(ctx))
	}
	res.files = t.uploadArtifacts(ctx, sb)
	res.swarm = t.collectSwarm(ctx, task, sb)
	return res
}

// collectSwarm reads what a swarm phase keeps from the workspace (it is
// deleted when execute returns); finish stores it with the outcome.
func (t *trialRun) collectSwarm(ctx context.Context, task config.TaskSpec, sb sandbox.Sandbox) *swarm.Outputs {
	swarmID, phase, err := swarm.PhaseOf(ctx, t.r.DB, t.trial.ExperimentID)
	if err != nil {
		t.note("swarm", map[string]any{"error": err.Error(), "level": "error"})
		return nil
	}
	if phase != swarm.PhaseDiscover && phase != swarm.PhaseVerify {
		return nil
	}
	out, warning := swarm.Collect(phase, swarmID, task.ID, sb.Dir(), sb.Collect)
	data := map[string]any{"phase": phase, "findings": len(out.Findings), "poc_files": len(out.PoC)}
	if warning != "" {
		data["message"], data["level"] = warning, "warn"
	} else {
		data["message"] = fmt.Sprintf("swarm %s: %d findings, %d PoC files", phase, len(out.Findings), len(out.PoC))
	}
	t.note("swarm", data)
	return out
}

// stopped turns an error from a sandbox run into the result: a cancelled
// trial context keeps its cause, anything else is the sandbox failing.
func (t *trialRun) stopped(ctx context.Context, res result, stage string, err error) result {
	if ctx.Err() != nil {
		res.exit = Exit{}
		return res
	}
	res.exit.SandboxError = fmt.Sprintf("%s: %v", stage, err)
	return res
}

// finish records the outcome. Grades, the score, artifacts and the trial's
// final status go in one transaction behind Complete's fence: a runner that
// lost its lease writes none of them.
func (t *trialRun) finish(ctx context.Context, res result) error {
	cleanupCtx, cancel := cleanupContext(ctx)
	defer cancel()
	r, trial := t.r, t.trial
	outcome := Classify(res.exit)
	if ctx.Err() != nil {
		switch cause := context.Cause(ctx); {
		case errors.Is(cause, errShutdown):
			// Not the trial's fault, and not done: give it back.
			t.status("released", map[string]any{"reason": cause.Error()})
			return t.release(cleanupCtx)
		case errors.Is(cause, errLeaseLost):
			return nil // someone else owns it now; nothing to write
		default:
			outcome = Outcome{Status: "cancelled", Error: cause.Error()}
		}
	}

	var recorded bool
	err := pgx.BeginFunc(cleanupCtx, r.DB, func(tx pgx.Tx) error {
		ok, err := Complete(cleanupCtx, tx, r.Config.RunnerID, trial.ID, outcome, time.Now())
		if err != nil || !ok {
			recorded = false
			return err
		}
		recorded = true
		if err := insertGrades(cleanupCtx, tx, trial, res.grades); err != nil {
			return err
		}
		if err := insertArtifacts(cleanupCtx, tx, trial, res.files); err != nil {
			return err
		}
		return swarm.RecordOutputs(cleanupCtx, tx, trial, res.swarm)
	})
	if err != nil {
		return fmt.Errorf("record outcome: %w", err)
	}
	if !recorded {
		slog.Warn("dropped a late result: the lease was lost", "trial", trial.ID)
		return nil
	}
	data := map[string]any{"status": outcome.Status}
	if outcome.FailureKind != "" {
		data["failure_kind"] = outcome.FailureKind
		data["level"] = "error"
	}
	if outcome.Error != "" {
		data["error"] = outcome.Error
	}
	if outcome.ExitCode != nil {
		data["exit_code"] = *outcome.ExitCode
	}
	t.emit("status", data)
	return nil
}

// release hands a trial back to the queue (shutdown), if we still hold it.
// The attempt it used still counts against max_attempts.
func (t *trialRun) release(ctx context.Context) error {
	_, err := t.r.DB.Exec(ctx, `UPDATE trials
		SET status = 'queued', lease_owner = NULL, lease_expires_at = NULL, started_at = NULL
		WHERE id = $1 AND lease_owner = $2 AND status IN ('leased', 'running')`,
		t.trial.ID, t.r.Config.RunnerID)
	return err
}

// ── steps ────────────────────────────────────────────────────────────────

func (t *trialRun) load(ctx context.Context) (config.TaskSpec, config.ExperimentSpec, experiments.TrialPlan, error) {
	var task config.TaskSpec
	var spec config.ExperimentSpec
	var plan experiments.TrialPlan
	var taskRaw, specRaw []byte
	err := t.r.DB.QueryRow(ctx, `SELECT k.spec, e.spec FROM tasks k, experiments e
		WHERE k.id = $1 AND e.id = $2`, t.trial.TaskID, t.trial.ExperimentID).Scan(&taskRaw, &specRaw)
	if err != nil {
		return task, spec, plan, err
	}
	if err := json.Unmarshal(taskRaw, &task); err != nil {
		return task, spec, plan, fmt.Errorf("task spec: %w", err)
	}
	if err := json.Unmarshal(specRaw, &spec); err != nil {
		return task, spec, plan, fmt.Errorf("experiment spec: %w", err)
	}
	if err := json.Unmarshal(t.trial.Plan, &plan); err != nil {
		return task, spec, plan, fmt.Errorf("trial plan: %w", err)
	}
	return task, spec, plan, nil
}

// markRunning moves the trial from leased to running; false when the lease
// is no longer ours.
func (t *trialRun) markRunning(ctx context.Context) (bool, error) {
	tag, err := t.r.DB.Exec(ctx, `UPDATE trials SET status = 'running', started_at = $3
		WHERE id = $1 AND lease_owner = $2 AND status = 'leased'`,
		t.trial.ID, t.r.Config.RunnerID, time.Now())
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	_, err = t.r.DB.Exec(ctx, `UPDATE experiments SET status = 'running'
		WHERE id = $1 AND status = 'queued'`, t.trial.ExperimentID)
	return true, err
}

// issueGatewayKey stores a per-trial gk_ key and returns its plaintext. The
// sandbox gets this instead of any provider key.
func (t *trialRun) issueGatewayKey(ctx context.Context, spec config.ExperimentSpec, plan experiments.TrialPlan) (string, error) {
	key := tenancy.GenerateKey("gk")
	var budget *decimal.Decimal
	if spec.Budget.PerTrialUSD != nil {
		b := decimal.NewFromFloat(*spec.Budget.PerTrialUSD)
		budget = &b
	}
	timeout := time.Duration(float64(plan.Timeout) * float64(time.Second))
	_, err := t.r.DB.Exec(ctx, `INSERT INTO gateway_keys (tenant_id, trial_id, prefix, key_hash, budget_usd, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		t.trial.TenantID, t.trial.ID, key.Prefix, key.KeyHash, budget, time.Now().Add(timeout+gatewayKeyGrace))
	return key.Plaintext, err
}

func (t *trialRun) revokeGatewayKeys(ctx context.Context) {
	_, err := t.r.DB.Exec(ctx, `UPDATE gateway_keys SET revoked_at = now()
		WHERE trial_id = $1 AND revoked_at IS NULL`, t.trial.ID)
	if err != nil {
		slog.Error("revoke gateway key", "trial", t.trial.ID, "err", err)
	}
}

// network maps the experiment's sandbox policy to a Docker network.
func (t *trialRun) network(spec config.ExperimentSpec) (string, error) {
	switch spec.Sandbox.Network {
	case "none":
		return "", nil
	case "gateway-only", "":
		if t.r.Config.GatewayNetwork == "" {
			// Fail closed: Docker's default network has full internet.
			return "", errors.New("sandbox.network is gateway-only but this runner has no GATEWAY_NETWORK " +
				"(run backend/scripts/gateway-network.sh, or use sandbox.network: none)")
		}
		return t.r.Config.GatewayNetwork, nil
	}
	return "", fmt.Errorf("sandbox.network %q is not supported yet", spec.Sandbox.Network)
}

// stage writes the task into the fresh workspace: task/prompt.md,
// task/task.json, an empty out/, and the repo when the task has one.
func (t *trialRun) stage(sb sandbox.Sandbox, task config.TaskSpec) error {
	if _, err := sb.StageBytes("task/prompt.md", []byte(task.Prompt)); err != nil {
		return err
	}
	taskJSON, err := json.MarshalIndent(task, "", "  ")
	if err != nil {
		return err
	}
	if _, err := sb.StageBytes("task/task.json", taskJSON); err != nil {
		return err
	}
	if _, err := sb.StageBytes("out/.keep", nil); err != nil {
		return err
	}
	// Task files (validated relative paths; StageBytes refuses escapes too).
	for name, content := range task.Files {
		if _, err := sb.StageBytes("task/files/"+name, []byte(content)); err != nil {
			return err
		}
	}
	if task.Repo == nil {
		if _, err := sb.StageBytes("repo/.keep", nil); err != nil {
			return err
		}
	} else {
		repoDir := filepath.Join(sb.Dir(), "repo") // fresh workspace: nothing planted yet
		cacheRoot := t.r.Config.GitCacheRoot
		if cacheRoot == "" {
			cacheRoot = filepath.Join(t.r.Config.WorkspaceRoot, "_git-cache")
		}
		if _, err := gitfetch.ResolveSource(*task.Repo, repoDir, cacheRoot); err != nil {
			return err
		}
	}
	// The agent's container runs with every capability dropped, so even its
	// root user can't write to a directory it doesn't own. The trial
	// directory above is 0700, so opening these up exposes nothing to other
	// host users.
	for _, dir := range []string{".", "out", "repo"} {
		if err := os.Chmod(filepath.Join(sb.Dir(), dir), 0o777); err != nil {
			return err
		}
	}
	return nil
}

// runtimeEnv is the plan's env plus the runtime's named tenant secrets
// (step 13 decrypts them).
func (t *trialRun) runtimeEnv(ctx context.Context, plan experiments.TrialPlan) (map[string]string, error) {
	env := map[string]string{}
	for k, v := range plan.Env {
		env[k] = v
	}
	if len(plan.Runtime.Secrets) == 0 {
		return env, nil
	}
	secrets, err := t.r.tenantSecrets(ctx, t.trial.TenantID, plan.Runtime.Secrets)
	if err != nil {
		return nil, err
	}
	for k, v := range secrets {
		env[k] = v
	}
	return env, nil
}

func (t *trialRun) grade(ctx context.Context, spec config.ExperimentSpec, task config.TaskSpec, sb sandbox.Sandbox) []graders.Result {
	var results []graders.Result
	for _, gs := range spec.Graders {
		g, err := graders.Build(gs)
		if err == nil {
			var res graders.Result
			res, err = g.Grade(ctx, graders.Context{Task: task, Sandbox: sb, Workspace: sb.Dir()})
			if err == nil {
				results = append(results, res)
				t.emit("note", map[string]any{"message": "graded " + gs.Name, "grader": gs.Name, "passed": res.Passed})
				continue
			}
		}
		if ctx.Err() != nil {
			return results
		}
		results = append(results, graders.Result{Grader: gs.Name,
			Details: map[string]any{"reason": "grader error: " + err.Error()}})
	}
	return results
}

// harnessDir, in the workspace, is where a harness keeps files of its own,
// such as the transcript. They are saved like out/, but kept away from it:
// agents that find their own transcript in out/ waste time reading it.
const harnessDir = ".harness"

// uploadArtifacts keeps the files the agent left in out/. The sandbox has
// stopped, so nothing can swap a file for a link under us.
func (t *trialRun) uploadArtifacts(ctx context.Context, sb sandbox.Sandbox) []artifactFile {
	store := t.r.Artifacts
	if store == nil {
		return nil
	}
	// The harness's own files first, so an agent can't shadow them.
	paths, err := sb.Collect([]string{harnessDir + "/**", "out/**"})
	if err != nil {
		t.note("artifacts", map[string]any{"error": err.Error(), "level": "error"})
		return nil
	}
	// Collect returns paths under the workspace as given (not resolved), so
	// names are taken relative to the same, unresolved out/.
	outDir, ownDir := filepath.Join(sb.Dir(), "out"), filepath.Join(sb.Dir(), harnessDir)
	seen := map[string]bool{}
	var files []artifactFile
	var total int64
	for _, p := range paths {
		base := outDir
		if strings.HasPrefix(p, ownDir+string(filepath.Separator)) {
			base = ownDir
		}
		rel, err := filepath.Rel(base, p)
		if err != nil || rel == ".keep" || seen[rel] {
			continue
		}
		seen[rel] = true
		info, err := os.Stat(p)
		if err != nil || info.Size() > maxArtifactBytes || total+info.Size() > maxArtifactTotal || len(files) >= maxArtifacts {
			t.note("artifacts", map[string]any{"message": "skipped " + rel + " (too large, or too many files)", "level": "warn"})
			continue
		}
		content, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		// Store keys can't contain "/": escape nested paths into one name
		// (reversibly: "%" is escaped too).
		name := filepath.ToSlash(rel)
		key := url.QueryEscape(name)
		if _, err := store.Upload(ctx, t.trial.ID.String(), "out", key, content); err != nil {
			t.note("artifacts", map[string]any{"message": "upload " + name + ": " + err.Error(), "level": "error"})
			continue
		}
		total += info.Size()
		files = append(files, artifactFile{name: name, key: storageKey(t.trial.ID, key), size: info.Size()})
	}
	return files
}

func storageKey(trialID uuid.UUID, filename string) string {
	return trialID.String() + "/out/" + filename
}

func (t *trialRun) spend(ctx context.Context) (decimal.Decimal, decimal.NullDecimal, error) {
	var spent decimal.Decimal
	var budget decimal.NullDecimal
	err := t.r.DB.QueryRow(ctx, `SELECT t.cost_usd, k.budget_usd FROM trials t
		LEFT JOIN gateway_keys k ON k.trial_id = t.id WHERE t.id = $1
		ORDER BY k.expires_at DESC NULLS LAST LIMIT 1`, t.trial.ID).Scan(&spent, &budget)
	return spent, budget, err
}

func insertGrades(ctx context.Context, tx pgx.Tx, trial db.Trial, results []graders.Result) error {
	var sum float64
	var scored int
	for _, g := range results {
		details := g.Details
		if details == nil {
			details = map[string]any{}
		}
		raw, err := json.Marshal(details)
		if err != nil {
			raw = []byte(`{}`)
		}
		_, err = tx.Exec(ctx, `INSERT INTO grades (tenant_id, trial_id, grader, passed, score, details)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (trial_id, grader) DO UPDATE
			SET passed = EXCLUDED.passed, score = EXCLUDED.score, details = EXCLUDED.details, created_at = now()`,
			trial.TenantID, trial.ID, g.Grader, g.Passed, g.Score, json.RawMessage(raw))
		if err != nil {
			return fmt.Errorf("grade %s: %w", g.Grader, err)
		}
		if g.Score != nil {
			sum += *g.Score
			scored++
		}
	}
	var score *float64
	if scored > 0 {
		mean := sum / float64(scored)
		score = &mean
	}
	_, err := tx.Exec(ctx, `UPDATE trials SET score = $2 WHERE id = $1`, trial.ID, score)
	return err
}

func insertArtifacts(ctx context.Context, tx pgx.Tx, trial db.Trial, files []artifactFile) error {
	for _, f := range files {
		_, err := tx.Exec(ctx, `INSERT INTO artifacts (tenant_id, trial_id, name, size, storage_key)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (trial_id, name) DO UPDATE SET size = EXCLUDED.size, storage_key = EXCLUDED.storage_key`,
			trial.TenantID, trial.ID, f.name, f.size, f.key)
		if err != nil {
			return fmt.Errorf("artifact %s: %w", f.name, err)
		}
	}
	return nil
}

// ── trace events ─────────────────────────────────────────────────────────

// startSeq continues the trial's event numbering after any earlier
// attempt's events.
func (t *trialRun) startSeq(ctx context.Context) error {
	var next int64
	err := t.r.DB.QueryRow(ctx, `SELECT coalesce(max(seq), -1) + 1 FROM trial_events WHERE trial_id = $1`,
		t.trial.ID).Scan(&next)
	t.seq.Store(next)
	return err
}

func (t *trialRun) emit(kind string, data map[string]any) {
	if _, ok := data["source"]; !ok {
		data["source"] = "runner"
	}
	t.r.Sink.Emit(telemetry.TrialEvent{
		TenantID: t.trial.TenantID,
		TrialID:  t.trial.ID,
		Seq:      int(t.seq.Add(1) - 1),
		TS:       time.Now().UTC(),
		Kind:     kind,
		Data:     data,
	})
}

func (t *trialRun) status(status string, extra map[string]any) {
	data := map[string]any{"status": status}
	for k, v := range extra {
		data[k] = v
	}
	t.emit("status", data)
}

func (t *trialRun) note(what string, data map[string]any) {
	data["note"] = what
	t.emit("note", data)
}

// logLine returns an output callback that emits one log event per line.
func (t *trialRun) logLine(source string) func(string) {
	return func(line string) {
		t.emit("log", map[string]any{"message": line, "source": source})
	}
}

// ── helpers ──────────────────────────────────────────────────────────────

// Labels the runner puts on every sandbox, so a restarted runner can find
// the ones it left behind (ReapOrphans).
const (
	LabelTrial  = "orch.trial"
	LabelRunner = "orch.runner"
)

func (t *trialRun) leasedAt() time.Time {
	lease := t.r.Config.Lease
	if lease <= 0 {
		lease = LeaseDuration
	}
	if t.trial.LeaseExpiresAt != nil {
		return t.trial.LeaseExpiresAt.Add(-lease)
	}
	return time.Now()
}

func paramsJSON(params map[string]any) string {
	if params == nil {
		return "{}"
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// writeEnvFile writes a Docker env file readable only by the runner. The
// format has no quoting, so a newline in a value would inject a variable;
// such values are refused.
func writeEnvFile(path string, env map[string]string) error {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		v := env[k]
		if k == "" || strings.ContainsAny(k, "=\n\r\x00") || strings.ContainsAny(v, "\n\r\x00") {
			return fmt.Errorf("environment variable %q can't go in an env file", k)
		}
		b.WriteString(k + "=" + v + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600) // WriteFile keeps an existing file's mode
}

// tenantSecrets decrypts the named tenant secrets a runtime asks for. A
// missing one is an error: the harness would fail in a confusing way
// without it.
func (r *Runner) tenantSecrets(ctx context.Context, tenantID uuid.UUID, names []string) (map[string]string, error) {
	if r.Secrets == nil {
		return nil, errors.New("this runtime needs tenant secrets but the runner has no SECRETS_MASTER_KEY")
	}
	got, err := tenancy.GetSecrets(ctx, r.DB, r.Secrets, tenantID, names)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if _, ok := got[name]; !ok {
			return nil, fmt.Errorf("the runtime needs secret %q, which this tenant hasn't set (orch admin set-secret)", name)
		}
	}
	return got, nil
}
