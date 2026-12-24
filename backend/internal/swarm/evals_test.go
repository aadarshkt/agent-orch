package swarm_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aadarshkt/agent-orch/backend/internal/offpeak"
	"github.com/aadarshkt/agent-orch/backend/internal/swarm"
)

// The eval views (migration 00005) over a finished toy swarm: the numbers the
// dashboards show must match what the swarm did.
func TestEvalViewsDescribeARun(t *testing.T) {
	w := newWorld(t)
	repo := toyRepo(t)
	ctx := context.Background()

	if _, err := w.pool.Exec(ctx, `INSERT INTO evals_targets (name, repo_path, bug_file, difficulty)
		VALUES ('toy', $1, 'store.py', 'trivial')`, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, `INSERT INTO evals_target_models (target, model, valid) VALUES ('toy', 'm', false)`); err != nil {
		t.Fatal(err)
	}

	var created swarm.Detail
	if code := w.do(t, "POST", "/swarms", w.key, map[string]any{"yaml": swarmYAML(repo)}, &created); code != http.StatusCreated {
		t.Fatalf("POST /swarms: %d", code)
	}
	// One model call billed at peak (a Tuesday, 07:00 UTC) and one not.
	var trialID string
	if err := w.pool.QueryRow(ctx, `SELECT t.id FROM trials t JOIN experiments e ON e.id = t.experiment_id
		WHERE e.swarm_id = $1 LIMIT 1`, created.ID).Scan(&trialID); err != nil {
		t.Fatal(err)
	}
	for i, at := range []string{"2026-12-22T07:00:00Z", "2026-12-22T15:00:00Z"} {
		if _, err := w.pool.Exec(ctx, `INSERT INTO llm_calls
			(tenant_id, trial_id, seq, provider, model, started_at, duration_ms, status_code, input_tokens, output_tokens, cost_usd)
			VALUES ($1, $2, $3, 'commandcode', 'deepseek/deepseek-v4.1-flash', $4, 1000, 200, 10, 5, 0.001)`,
			w.tenantID, trialID, i, at); err != nil {
			t.Fatal(err)
		}
	}

	d := w.drain(t, created.ID)
	if d.Phase != swarm.PhaseDone {
		t.Fatalf("phase %s", d.Phase)
	}
	if d.Stats.Calls != 2 || d.Stats.PeakCalls != 1 {
		t.Fatalf("report calls = %d, peak %d; want 2 and 1", d.Stats.Calls, d.Stats.PeakCalls)
	}

	var (
		target, phase                            string
		cutoffValid, knownFound                  *bool
		agents, hit, findings, groups, confirmed int
		knownGroups, peak, calls                 int
		falsePositives, unverified               *int
		firstKnown                               *float64
	)
	if err := w.pool.QueryRow(ctx, `SELECT target, phase, cutoff_valid, known_found, discover_agents, agents_found_known,
			findings, groups, confirmed, known_bug_groups, false_positives, peak_calls, first_known_finding_s, unverified,
			(SELECT count(*) FROM evals_llm_calls WHERE swarm_id = r.id)
		FROM evals_runs r WHERE id = $1`, d.ID).Scan(&target, &phase, &cutoffValid, &knownFound, &agents, &hit,
		&findings, &groups, &confirmed, &knownGroups, &falsePositives, &peak, &firstKnown, &unverified, &calls); err != nil {
		t.Fatal(err)
	}
	// 2 replicas x 2 scopes: every agent reports the real bug (store.py), and
	// injection also a look-alike (config.py) that doesn't reproduce.
	if target != "toy" || phase != "done" || cutoffValid == nil || *cutoffValid || knownFound == nil || !*knownFound {
		t.Fatalf("run: target %q phase %q cutoff_valid %v known_found %v", target, phase, cutoffValid, knownFound)
	}
	if agents != 4 || hit != 4 || findings != 6 || groups != 2 || confirmed != 1 || knownGroups != 1 ||
		falsePositives == nil || *falsePositives != 1 || unverified == nil || *unverified != 0 || peak != 1 || calls != 2 || firstKnown == nil {
		t.Fatalf("run: agents %d hit %d findings %d groups %d confirmed %d known %d fp %v unverified %v peak %d calls %d first %v",
			agents, hit, findings, groups, confirmed, knownGroups, falsePositives, unverified, peak, calls, firstKnown)
	}

	var inFile, knownReports int
	if err := w.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE in_target_file), count(*) FILTER (WHERE verdict = 'known_bug')
		FROM evals_findings WHERE swarm_id = $1`, d.ID).Scan(&inFile, &knownReports); err != nil {
		t.Fatal(err)
	}
	if inFile != 4 || knownReports != 4 {
		t.Fatalf("findings in the bug's file %d, known-bug reports %d; want 4 and 4", inFile, knownReports)
	}

	var rate, hitRate float64
	if err := w.pool.QueryRow(ctx, `SELECT detection_rate, agent_hit_rate FROM evals_model_target WHERE model = 'm' AND target = 'toy'`).
		Scan(&rate, &hitRate); err != nil {
		t.Fatal(err)
	}
	if rate != 1 || hitRate != 1 {
		t.Fatalf("model_target: detection %v, agent hit %v", rate, hitRate)
	}
	var scopeHit float64
	if err := w.pool.QueryRow(ctx, `SELECT known_hit_rate FROM evals_scope_stats WHERE scope = 'path-traversal'`).Scan(&scopeHit); err != nil {
		t.Fatal(err)
	}
	if scopeHit != 1 {
		t.Fatalf("path-traversal hit rate %v, want 1", scopeHit)
	}
}

// evals_is_peak (SQL, for dashboards) and offpeak.InPeak (Go, for the runner
// and the gateway) must agree on every hour of a week.
func TestPeakHoursAgreeInSQLAndGo(t *testing.T) {
	w := newWorld(t)
	start := time.Date(2026, 12, 21, 0, 30, 0, 0, time.UTC) // a Monday
	for h := 0; h < 7*24; h++ {
		at := start.Add(time.Duration(h) * time.Hour)
		var sql bool
		if err := w.pool.QueryRow(context.Background(), `SELECT evals_is_peak('commandcode', 'deepseek/deepseek-v4.1-flash', $1)`, at).Scan(&sql); err != nil {
			t.Fatal(err)
		}
		if sql != offpeak.InPeak(at) {
			t.Fatalf("%s: SQL says peak=%v, Go says %v", at, sql, offpeak.InPeak(at))
		}
	}
}
