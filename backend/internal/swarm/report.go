package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/gateway"
	"github.com/aadarshkt/agent-orch/backend/internal/offpeak"
)

// The read side: what the API, the CLI and the UI show about a swarm. Every
// query filters on the tenant, as well as running under row-level security.

// Summary is one row of the swarm list.
type Summary struct {
	ID          uuid.UUID  `json:"id"`
	Name        string     `json:"name"`
	Phase       string     `json:"phase"`
	Error       *string    `json:"error"`
	Repo        string     `json:"repo"`
	Commit      string     `json:"commit"`
	FixedCommit string     `json:"fixed_commit"`
	CreatedAt   time.Time  `json:"created_at"`
	FinishedAt  *time.Time `json:"finished_at"`
	Findings    int        `json:"findings"`
	GroupCount  int        `json:"group_count"` // distinct findings
	Confirmed   int        `json:"confirmed"`
	CostUSD     float64    `json:"cost_usd"`
}

// PhaseExperiment is the experiment one phase ran as.
type PhaseExperiment struct {
	Phase     string    `json:"phase"`
	ID        uuid.UUID `json:"id"`
	Status    string    `json:"status"`
	Trials    int       `json:"trials"`
	Active    int       `json:"active"` // queued, leased or running
	Succeeded int       `json:"succeeded"`
	Failed    int       `json:"failed"`
	Cancelled int       `json:"cancelled"`
	CostUSD   float64   `json:"cost_usd"`
}

// Verdicts of a group, from its replay results.
const (
	VerdictPending       = "pending"           // not verified yet
	VerdictNoPoC         = "no_poc"            // the verifier wrote no run.sh
	VerdictReplayError   = "replay_error"      // the replay couldn't run (infra)
	VerdictNotReproduced = "not_reproduced"    // the PoC failed in a clean checkout
	VerdictConfirmed     = "confirmed"         // the PoC works (and, with a fix, stops working there)
	VerdictStillAtFix    = "confirmed_not_fix" // works, but also at fixed_commit: not the known bug
)

// GroupOut is a deduplicated finding and where it stands.
type GroupOut struct {
	ID                 uuid.UUID  `json:"id"`
	Title              string     `json:"title"`
	CWE                string     `json:"cwe"`
	Severity           string     `json:"severity"`
	File               string     `json:"file"`
	LineStart          *int       `json:"line_start"`
	LineEnd            *int       `json:"line_end"`
	Description        string     `json:"description"`
	Reports            int        `json:"reports"`
	Scopes             []string   `json:"scopes"`
	PoCFiles           []string   `json:"poc_files"`
	VerifyTrialID      *uuid.UUID `json:"verify_trial_id"`
	VulnReplayTrialID  *uuid.UUID `json:"vuln_replay_trial_id"`
	FixedReplayTrialID *uuid.UUID `json:"fixed_replay_trial_id"`
	Confirmed          *bool      `json:"confirmed"`
	FixedReplayPassed  *bool      `json:"fixed_replay_passed"`
	Verdict            string     `json:"verdict"`
	CostUSD            float64    `json:"cost_usd"` // verification + replay
}

// Stats is the report's headline: what GOALS step 1 asks to see.
type Stats struct {
	Findings  int `json:"findings"`
	Groups    int `json:"groups"`
	WithPoC   int `json:"with_poc"`
	Confirmed int `json:"confirmed"`
	// Groups verification rejected (the PoC did not work); nil until the
	// swarm is done. Groups it never decided are in Unverified, not here.
	FalsePositives *int `json:"false_positives"`
	// Groups without a verdict (their verify trial failed or timed out); nil
	// until the swarm is done.
	Unverified *int `json:"unverified"`
	// With fixed_commit: some confirmed PoC stops working at the fix. Nil
	// without a fixed_commit, or until the swarm is done.
	KnownVulnFound   *bool    `json:"known_vuln_found"`
	CostUSD          float64  `json:"cost_usd"`
	CostPerConfirmed *float64 `json:"cost_per_confirmed_usd"`
	// Model calls, and how many were billed at peak rates (a model with peak
	// prices, called in its peak hours).
	Calls     int `json:"llm_calls"`
	PeakCalls int `json:"peak_calls"`
}

// Detail is one swarm with its phases, groups and headline numbers.
type Detail struct {
	Summary
	Spec        map[string]any    `json:"spec"`
	Experiments []PhaseExperiment `json:"experiments"`
	Stats       Stats             `json:"stats"`
	Groups      []GroupOut        `json:"groups"`
	// Warnings say what the results may be missing; empty when every trial
	// of every finished phase succeeded.
	Warnings []string `json:"warnings"`
}

// FindingOut is one reported finding.
type FindingOut struct {
	ID          uuid.UUID  `json:"id"`
	TrialID     uuid.UUID  `json:"trial_id"`
	GroupID     *uuid.UUID `json:"group_id"`
	Scope       string     `json:"scope"`
	Title       string     `json:"title"`
	CWE         string     `json:"cwe"`
	Severity    string     `json:"severity"`
	File        string     `json:"file"`
	LineStart   *int       `json:"line_start"`
	LineEnd     *int       `json:"line_end"`
	Description string     `json:"description"`
	Evidence    string     `json:"evidence"`
	PoCHint     string     `json:"poc_hint"`
}

// GroupDetail is one group with its PoC and the findings merged into it.
type GroupDetail struct {
	Group    GroupOut          `json:"group"`
	PoC      map[string]string `json:"poc"`
	Findings []FindingOut      `json:"findings"`
}

const summarySelect = `SELECT s.id, s.name, s.phase, s.error,
		coalesce(s.spec->'target'->>'repo', ''), coalesce(s.spec->'target'->>'commit', ''),
		coalesce(s.spec->'target'->>'fixed_commit', ''), s.created_at, s.finished_at,
		(SELECT count(*) FROM findings f WHERE f.swarm_id = s.id),
		(SELECT count(*) FROM finding_groups g WHERE g.swarm_id = s.id),
		(SELECT count(*) FROM finding_groups g WHERE g.swarm_id = s.id AND g.confirmed),
		(SELECT coalesce(sum(t.cost_usd), 0)::float8 FROM trials t
			JOIN experiments e ON e.id = t.experiment_id WHERE e.swarm_id = s.id)
	FROM swarms s`

func scanSummary(row pgx.Row) (Summary, error) {
	var s Summary
	err := row.Scan(&s.ID, &s.Name, &s.Phase, &s.Error, &s.Repo, &s.Commit, &s.FixedCommit,
		&s.CreatedAt, &s.FinishedAt, &s.Findings, &s.GroupCount, &s.Confirmed, &s.CostUSD)
	return s, err
}

// List returns the tenant's swarms, newest first.
func List(ctx context.Context, q db.DBTX, tenantID uuid.UUID, limit int) ([]Summary, error) {
	rows, err := q.Query(ctx, summarySelect+` WHERE s.tenant_id = $1 ORDER BY s.created_at DESC, s.id LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Summary{}
	for rows.Next() {
		s, err := scanSummary(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Get returns one swarm's detail, or ErrNotFound.
func Get(ctx context.Context, q db.DBTX, tenantID, id uuid.UUID) (Detail, error) {
	sum, err := scanSummary(q.QueryRow(ctx, summarySelect+` WHERE s.tenant_id = $1 AND s.id = $2`, tenantID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Detail{}, ErrNotFound
	}
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Summary: sum, Spec: map[string]any{}, Experiments: []PhaseExperiment{}, Groups: []GroupOut{}}

	var specRaw []byte
	if err := q.QueryRow(ctx, `SELECT spec FROM swarms WHERE id = $1 AND tenant_id = $2`, id, tenantID).Scan(&specRaw); err != nil {
		return Detail{}, err
	}
	if err := json.Unmarshal(specRaw, &d.Spec); err != nil {
		return Detail{}, fmt.Errorf("swarm %s spec: %w", id, err)
	}

	rows, err := q.Query(ctx, `SELECT e.swarm_phase, e.id, e.status, count(t.id),
			count(t.id) FILTER (WHERE t.status IN ('queued', 'leased', 'running')),
			count(t.id) FILTER (WHERE t.status = 'succeeded'),
			count(t.id) FILTER (WHERE t.status = 'failed'),
			count(t.id) FILTER (WHERE t.status = 'cancelled'),
			coalesce(sum(t.cost_usd), 0)::float8
		FROM experiments e LEFT JOIN trials t ON t.experiment_id = e.id
		WHERE e.swarm_id = $1 AND e.tenant_id = $2
		GROUP BY e.id ORDER BY e.created_at`, id, tenantID)
	if err != nil {
		return Detail{}, err
	}
	for rows.Next() {
		var p PhaseExperiment
		if err := rows.Scan(&p.Phase, &p.ID, &p.Status, &p.Trials, &p.Active, &p.Succeeded, &p.Failed, &p.Cancelled, &p.CostUSD); err != nil {
			rows.Close()
			return Detail{}, err
		}
		d.Experiments = append(d.Experiments, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Detail{}, err
	}

	d.Groups, err = groups(ctx, q, tenantID, id, uuid.Nil, sum.Phase)
	if err != nil {
		return Detail{}, err
	}
	d.Stats = stats(sum, d.Groups)
	if d.Stats.Calls, d.Stats.PeakCalls, err = peakCalls(ctx, q, tenantID, id); err != nil {
		return Detail{}, err
	}
	d.Warnings = warnings(d.Experiments)
	return d, nil
}

// peakCalls counts a swarm's model calls, and those billed at peak rates.
func peakCalls(ctx context.Context, q db.DBTX, tenantID, swarmID uuid.UUID) (calls, peak int, err error) {
	rows, err := q.Query(ctx, `SELECT l.provider, l.model, l.started_at FROM llm_calls l
		JOIN trials t ON t.id = l.trial_id
		JOIN experiments e ON e.id = t.experiment_id
		WHERE l.tenant_id = $1 AND e.swarm_id = $2`, tenantID, swarmID)
	if err != nil {
		return 0, 0, fmt.Errorf("swarm calls: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var provider, model string
		var at time.Time
		if err := rows.Scan(&provider, &model, &at); err != nil {
			return 0, 0, err
		}
		calls++
		if p, ok := gateway.LookupPrice(provider, model); ok && p.Peak != nil && offpeak.InPeak(at) {
			peak++
		}
	}
	return calls, peak, rows.Err()
}

// warnings describes the phases that finished with failed trials.
func warnings(phases []PhaseExperiment) []string {
	missing := map[string]string{
		PhaseDiscover: "vulnerabilities may have been missed",
		PhaseVerify:   "some findings may not have been checked",
		PhaseReplay:   "some proofs of concept may not have been replayed",
	}
	out := []string{}
	for _, p := range phases {
		if p.Active == 0 && p.Failed > 0 {
			out = append(out, fmt.Sprintf("%d of %d %s trials failed or timed out: %s", p.Failed, p.Trials, p.Phase, missing[p.Phase]))
		}
	}
	return out
}

func stats(sum Summary, groups []GroupOut) Stats {
	st := Stats{Findings: sum.Findings, Groups: len(groups), CostUSD: sum.CostUSD}
	knownFound := false
	unconfirmed, unverified := 0, 0
	for _, g := range groups {
		if len(g.PoCFiles) > 0 {
			st.WithPoC++
		}
		switch {
		case g.Confirmed == nil:
			unverified++
		case *g.Confirmed:
			st.Confirmed++
			if g.FixedReplayPassed != nil && !*g.FixedReplayPassed {
				knownFound = true
			}
		default:
			unconfirmed++
		}
	}
	if st.Confirmed > 0 {
		per := st.CostUSD / float64(st.Confirmed)
		st.CostPerConfirmed = &per
	}
	if sum.Phase == PhaseDone {
		st.FalsePositives = &unconfirmed
		st.Unverified = &unverified
		if sum.FixedCommit != "" {
			st.KnownVulnFound = &knownFound
		}
	}
	return st
}

// groups returns the swarm's groups (one group when only isn't uuid.Nil).
func groups(ctx context.Context, q db.DBTX, tenantID, swarmID, only uuid.UUID, phase string) ([]GroupOut, error) {
	rows, err := q.Query(ctx, `SELECT g.id, g.title, g.cwe, g.severity, g.file, g.line_start, g.line_end,
			g.description, g.size,
			coalesce((SELECT array_agg(DISTINCT f.scope ORDER BY f.scope) FROM findings f WHERE f.group_id = g.id), '{}'),
			coalesce((SELECT array_agg(k ORDER BY k) FROM jsonb_object_keys(g.poc) k), '{}'),
			g.poc ? $4,
			g.verify_trial_id, g.vuln_replay_trial_id, g.fixed_replay_trial_id, g.confirmed, g.fixed_replay_passed,
			(SELECT coalesce(sum(t.cost_usd), 0)::float8 FROM trials t
				WHERE t.id IN (g.verify_trial_id, g.vuln_replay_trial_id, g.fixed_replay_trial_id))
		FROM finding_groups g
		WHERE g.swarm_id = $1 AND g.tenant_id = $2 AND ($3 = '00000000-0000-0000-0000-000000000000'::uuid OR g.id = $3)
		ORDER BY g.confirmed DESC NULLS LAST, g.size DESC, g.created_at, g.id`, swarmID, tenantID, only, PoCScript)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GroupOut{}
	for rows.Next() {
		var g GroupOut
		var hasScript *bool
		if err := rows.Scan(&g.ID, &g.Title, &g.CWE, &g.Severity, &g.File, &g.LineStart, &g.LineEnd,
			&g.Description, &g.Reports, &g.Scopes, &g.PoCFiles, &hasScript,
			&g.VerifyTrialID, &g.VulnReplayTrialID, &g.FixedReplayTrialID, &g.Confirmed, &g.FixedReplayPassed,
			&g.CostUSD); err != nil {
			return nil, err
		}
		g.Verdict = verdict(g, hasScript != nil && *hasScript, phase)
		out = append(out, g)
	}
	return out, rows.Err()
}

func verdict(g GroupOut, hasScript bool, phase string) string {
	switch {
	case g.Confirmed != nil && *g.Confirmed:
		if g.FixedReplayPassed != nil && *g.FixedReplayPassed {
			return VerdictStillAtFix
		}
		return VerdictConfirmed
	case g.Confirmed != nil:
		return VerdictNotReproduced
	case g.VulnReplayTrialID != nil:
		if Active(phase) {
			return VerdictPending
		}
		return VerdictReplayError
	case !hasScript && !Active(phase):
		return VerdictNoPoC
	case !hasScript && phase == PhaseReplay:
		return VerdictNoPoC
	}
	return VerdictPending
}

// GetGroup returns one group with its PoC and findings, or ErrNotFound.
func GetGroup(ctx context.Context, q db.DBTX, tenantID, swarmID, groupID uuid.UUID) (GroupDetail, error) {
	var phase string
	err := q.QueryRow(ctx, `SELECT phase FROM swarms WHERE id = $1 AND tenant_id = $2`, swarmID, tenantID).Scan(&phase)
	if errors.Is(err, pgx.ErrNoRows) {
		return GroupDetail{}, ErrNotFound
	}
	if err != nil {
		return GroupDetail{}, err
	}
	gs, err := groups(ctx, q, tenantID, swarmID, groupID, phase)
	if err != nil {
		return GroupDetail{}, err
	}
	if len(gs) == 0 {
		return GroupDetail{}, ErrNotFound
	}
	out := GroupDetail{Group: gs[0], PoC: map[string]string{}}
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT poc FROM finding_groups WHERE id = $1 AND tenant_id = $2`, groupID, tenantID).Scan(&raw); err != nil {
		return GroupDetail{}, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out.PoC); err != nil {
			return GroupDetail{}, fmt.Errorf("group %s poc: %w", groupID, err)
		}
	}
	out.Findings, err = Findings(ctx, q, tenantID, swarmID, &groupID)
	return out, err
}

// Findings returns a swarm's findings (one group's when group isn't nil).
func Findings(ctx context.Context, q db.DBTX, tenantID, swarmID uuid.UUID, group *uuid.UUID) ([]FindingOut, error) {
	rows, err := q.Query(ctx, `SELECT id, trial_id, group_id, scope, title, cwe, severity, file, line_start, line_end,
			description, evidence, poc_hint
		FROM findings WHERE swarm_id = $1 AND tenant_id = $2 AND ($3::uuid IS NULL OR group_id = $3)
		ORDER BY file, line_start NULLS LAST, created_at, id`, swarmID, tenantID, group)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FindingOut{}
	for rows.Next() {
		var f FindingOut
		if err := rows.Scan(&f.ID, &f.TrialID, &f.GroupID, &f.Scope, &f.Title, &f.CWE, &f.Severity, &f.File,
			&f.LineStart, &f.LineEnd, &f.Description, &f.Evidence, &f.PoCHint); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
