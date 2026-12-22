-- The eval layer: read-only views over swarms, trials, findings and model
-- calls, plus benchmark metadata (targets and which models may be scored on
-- them), for dashboards (evals/grafana) and ad-hoc SQL.
--
-- Everything is named evals_*, in the schema the migrations run in (tests
-- use one schema each). The views run with their owner's rights, and the
-- owner is not subject to row-level security, so a dashboard role needs
-- SELECT on these objects only, never on the tables underneath (tenant
-- secrets, gateway keys, API keys).
--
-- The benchmark tables are filled by `orch admin evals-sync` from
-- benchmarks/*/target.yaml; the views work without them (runs then show their
-- repo path as the target).

-- +goose Up

CREATE TABLE evals_targets (
    name              text PRIMARY KEY,
    repo_path         text UNIQUE,   -- swarms match on spec.target.repo
    upstream          text,
    advisory          text,
    cve               text,
    cwe               text[] NOT NULL DEFAULT '{}',
    severity          text,
    language          text,
    synthetic         boolean NOT NULL DEFAULT false,
    difficulty        text,
    bug_file          text,
    bug_functions     text[] NOT NULL DEFAULT '{}',
    bug_summary       text,
    vulnerable_commit text,
    fixed_commit      text,
    first_public      date,
    first_public_url  text,
    notes             text,
    synced_at         timestamptz NOT NULL DEFAULT now()
);

-- Whether a model may be scored on a target: its training cutoff must be
-- before the bug's first public date. valid is null when nobody knows.
CREATE TABLE evals_target_models (
    target   text NOT NULL REFERENCES evals_targets (name) ON DELETE CASCADE,
    model    text NOT NULL,
    cutoff   date,
    released date,
    source   text,
    valid    boolean,
    notes    text,
    PRIMARY KEY (target, model)
);

-- Model calls billed at peak rates: Command Code's DeepSeek models, Mon-Fri
-- 01:00-04:00 and 06:00-10:00 UTC. Keep in step with internal/offpeak.
-- +goose StatementBegin
CREATE FUNCTION evals_is_peak(provider text, model text, at timestamptz) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT provider = 'commandcode' AND model LIKE 'deepseek/%'
       AND extract(isodow FROM at AT TIME ZONE 'UTC') BETWEEN 1 AND 5
       AND extract(hour FROM at AT TIME ZONE 'UTC') IN (1, 2, 3, 6, 7, 8, 9)
$$;
-- +goose StatementEnd

-- One row per model call, with the swarm phase and scope it served.
CREATE VIEW evals_llm_calls AS
SELECT l.id, e.swarm_id, l.trial_id, e.swarm_phase AS phase,
       CASE WHEN e.swarm_phase = 'discover' THEN k.external_id END AS scope,
       l.seq, l.provider, l.model, l.started_at, l.duration_ms, l.status_code,
       l.status_code BETWEEN 200 AND 299 AS ok,
       l.input_tokens, l.output_tokens, l.cost_usd, l.stop_reason,
       jsonb_array_length(l.tool_calls) AS tool_calls,
       evals_is_peak(l.provider, l.model, l.started_at) AS peak,
       left(l.error, 300) AS error
FROM llm_calls l
JOIN trials t ON t.id = l.trial_id
JOIN experiments e ON e.id = t.experiment_id
JOIN tasks k ON k.id = t.task_id
WHERE e.swarm_id IS NOT NULL;

-- One row per tool call an agent made.
CREATE VIEW evals_tool_calls AS
SELECT c.swarm_id, c.trial_id, c.phase, c.scope, c.model, c.started_at,
       tc->>'name' AS tool, left(tc->>'args_preview', 300) AS args_preview
FROM evals_llm_calls c
JOIN llm_calls l ON l.id = c.id
CROSS JOIN LATERAL jsonb_array_elements(l.tool_calls) tc;

-- Finding groups with their verdict.
--   known_bug       confirmed, and its PoC stops working at the fix
--   confirmed       confirmed, but still works at the fix (another bug)
--   unconfirmed     verified, but the PoC did not work at the vulnerable commit
--   not_verified    no verdict yet (swarm still running, or it failed)
CREATE VIEW evals_groups AS
SELECT g.id, g.swarm_id, g.title, g.cwe, g.severity, g.file, g.line_start, g.line_end,
       g.size AS reports, g.created_at,
       CASE WHEN g.confirmed AND g.fixed_replay_passed IS FALSE THEN 'known_bug'
            WHEN g.confirmed THEN 'confirmed'
            WHEN g.confirmed IS FALSE THEN 'unconfirmed'
            ELSE 'not_verified' END AS verdict,
       g.confirmed, g.fixed_replay_passed,
       g.poc IS NOT NULL AND g.poc <> '{}'::jsonb AS has_poc,
       (SELECT count(*) FROM jsonb_object_keys(coalesce(g.poc, '{}'::jsonb))) AS poc_files,
       (SELECT string_agg(DISTINCT f.scope, ', ' ORDER BY f.scope) FROM findings f WHERE f.group_id = g.id) AS scopes,
       (SELECT count(DISTINCT f.trial_id) FROM findings f WHERE f.group_id = g.id) AS agents,
       g.verify_trial_id, g.vuln_replay_trial_id, g.fixed_replay_trial_id
FROM finding_groups g;

-- One row per finding an agent reported.
CREATE VIEW evals_findings AS
SELECT f.id, f.swarm_id, f.trial_id, t.seed AS replica, f.scope, f.title, f.cwe, f.severity,
       f.file, f.line_start, f.line_end, f.created_at,
       extract(epoch FROM f.created_at - s.created_at) AS seconds_after_start,
       f.group_id, g.title AS group_title, coalesce(g.verdict, 'not_verified') AS verdict,
       tg.bug_file IS NOT NULL AND f.file = tg.bug_file AS in_target_file,
       left(f.description, 1000) AS description
FROM findings f
JOIN swarms s ON s.id = f.swarm_id
JOIN trials t ON t.id = f.trial_id
LEFT JOIN evals_groups g ON g.id = f.group_id
LEFT JOIN evals_targets tg ON tg.repo_path = s.spec->'target'->>'repo';

-- One row per trial (agent) of a swarm, in any phase.
CREATE VIEW evals_agents AS
SELECT t.id, e.swarm_id, e.swarm_phase AS phase, k.external_id AS task,
       CASE WHEN e.swarm_phase = 'discover' THEN k.external_id END AS scope,
       t.seed AS replica, t.model, t.runtime_name AS runtime,
       t.status, t.failure_kind, t.exit_code,
       -- Command Code exits 8 when it runs out of turns.
       t.runtime_name = 'commandcode' AND t.exit_code = 8 AS hit_turn_limit,
       t.attempts, t.queued_at, t.started_at, t.finished_at,
       extract(epoch FROM t.started_at - t.queued_at) AS queued_s,
       extract(epoch FROM t.finished_at - t.started_at) AS duration_s,
       t.cost_usd, t.llm_calls AS calls, t.input_tokens, t.output_tokens,
       (SELECT count(*) FROM findings f WHERE f.trial_id = t.id) AS findings,
       (SELECT count(*) FROM findings f JOIN evals_groups g ON g.id = f.group_id
         WHERE f.trial_id = t.id AND g.verdict = 'known_bug') AS known_bug_findings,
       left(t.error, 300) AS error
FROM trials t
JOIN experiments e ON e.id = t.experiment_id
JOIN tasks k ON k.id = t.task_id
WHERE e.swarm_id IS NOT NULL;

-- One row per swarm phase.
CREATE VIEW evals_phases AS
SELECT a.swarm_id, a.phase,
       count(*) AS trials,
       count(*) FILTER (WHERE a.status = 'succeeded') AS succeeded,
       count(*) FILTER (WHERE a.status = 'failed') AS failed,
       count(*) FILTER (WHERE a.failure_kind = 'timeout') AS timed_out,
       count(*) FILTER (WHERE a.hit_turn_limit) AS hit_turn_limit,
       count(*) FILTER (WHERE a.status = 'cancelled') AS cancelled,
       min(a.started_at) AS started_at, max(a.finished_at) AS finished_at,
       extract(epoch FROM max(a.finished_at) - min(a.started_at)) AS wall_s,
       avg(a.duration_s) AS avg_trial_s,
       percentile_cont(0.9) WITHIN GROUP (ORDER BY a.duration_s) AS p90_trial_s,
       sum(a.cost_usd) AS cost_usd, sum(a.calls) AS calls,
       sum(a.input_tokens) AS input_tokens, sum(a.output_tokens) AS output_tokens,
       sum(a.findings) AS findings
FROM evals_agents a
GROUP BY a.swarm_id, a.phase;

-- One row per swarm: what was run, against what, and how it went.
CREATE VIEW evals_runs AS
SELECT s.id, tn.slug AS tenant, s.name,
       coalesce(tg.name, s.spec->'target'->>'repo') AS target,
       tg.name IS NOT NULL AS registered_target,
       coalesce(tg.synthetic, false) AS synthetic,
       tg.difficulty,
       s.spec->'target'->>'repo' AS repo, s.spec->'target'->>'commit' AS commit,
       s.spec->'target'->>'fixed_commit' AS fixed_commit,
       s.spec->>'model' AS model,
       nullif(s.spec->'verify'->>'model', '') AS verify_model,
       s.spec->'runtime'->>'name' AS runtime, s.spec->'runtime'->>'image' AS image,
       (s.spec->>'replicas')::int AS replicas,
       jsonb_array_length(s.spec->'scopes') AS scope_count,
       (SELECT string_agg(sc->>'id', ', ') FROM jsonb_array_elements(s.spec->'scopes') sc) AS scopes,
       (s.spec->'runtime'->'env'->>'CMD_MAX_TURNS')::int AS max_turns,
       (s.spec->'limits'->>'timeout')::int AS trial_timeout_s,
       s.spec->'sandbox'->>'network' AS network,
       CASE WHEN tg.synthetic THEN true ELSE tm.valid END AS cutoff_valid, tm.cutoff AS model_cutoff,
       s.phase, s.phase IN ('done', 'failed', 'cancelled') AS finished, left(s.error, 300) AS error,
       s.created_at, s.finished_at,
       extract(epoch FROM coalesce(s.finished_at, now()) - s.created_at) AS duration_s,
       -- agents
       ag.discover_agents, ag.discover_failed, ag.discover_timed_out, ag.discover_turn_limit,
       ag.verify_trials, ag.verify_failed, ag.replay_trials, ag.replay_failed,
       ag.agents_found_known,
       ag.cost_usd, ag.calls, ag.input_tokens, ag.output_tokens,
       -- findings
       fd.findings, gr.groups, gr.with_poc, gr.confirmed, gr.known_bug_groups,
       CASE WHEN s.phase = 'done' THEN gr.groups - gr.confirmed END AS false_positives,
       CASE WHEN s.phase = 'done' AND s.spec->'target'->>'fixed_commit' <> '' THEN gr.known_bug_groups > 0 END AS known_found,
       fd.first_finding_s, fd.first_known_finding_s,
       CASE WHEN gr.confirmed > 0 THEN ag.cost_usd / gr.confirmed END AS cost_per_confirmed,
       -- model calls
       lc.errors AS call_errors, lc.peak_calls, lc.p50_latency_ms, lc.p95_latency_ms, lc.tool_calls,
       '/swarms/' || s.id AS report_path
FROM swarms s
JOIN tenants tn ON tn.id = s.tenant_id
LEFT JOIN evals_targets tg ON tg.repo_path = s.spec->'target'->>'repo'
LEFT JOIN evals_target_models tm ON tm.target = tg.name AND tm.model = s.spec->>'model'
LEFT JOIN LATERAL (
    SELECT count(*) FILTER (WHERE a.phase = 'discover') AS discover_agents,
           count(*) FILTER (WHERE a.phase = 'discover' AND a.status = 'failed') AS discover_failed,
           count(*) FILTER (WHERE a.phase = 'discover' AND a.failure_kind = 'timeout') AS discover_timed_out,
           count(*) FILTER (WHERE a.phase = 'discover' AND a.hit_turn_limit) AS discover_turn_limit,
           count(*) FILTER (WHERE a.phase = 'verify') AS verify_trials,
           count(*) FILTER (WHERE a.phase = 'verify' AND a.status = 'failed') AS verify_failed,
           count(*) FILTER (WHERE a.phase = 'replay') AS replay_trials,
           count(*) FILTER (WHERE a.phase = 'replay' AND a.status = 'failed') AS replay_failed,
           count(*) FILTER (WHERE a.phase = 'discover' AND a.known_bug_findings > 0) AS agents_found_known,
           coalesce(sum(a.cost_usd), 0) AS cost_usd, coalesce(sum(a.calls), 0) AS calls,
           coalesce(sum(a.input_tokens), 0) AS input_tokens, coalesce(sum(a.output_tokens), 0) AS output_tokens
    FROM evals_agents a WHERE a.swarm_id = s.id
) ag ON true
LEFT JOIN LATERAL (
    SELECT count(*) AS findings,
           min(f.seconds_after_start) AS first_finding_s,
           min(f.seconds_after_start) FILTER (WHERE f.verdict = 'known_bug') AS first_known_finding_s
    FROM evals_findings f WHERE f.swarm_id = s.id
) fd ON true
LEFT JOIN LATERAL (
    SELECT count(*) AS groups,
           count(*) FILTER (WHERE g.has_poc) AS with_poc,
           count(*) FILTER (WHERE g.confirmed) AS confirmed,
           count(*) FILTER (WHERE g.verdict = 'known_bug') AS known_bug_groups
    FROM evals_groups g WHERE g.swarm_id = s.id
) gr ON true
LEFT JOIN LATERAL (
    SELECT count(*) FILTER (WHERE NOT c.ok) AS errors,
           count(*) FILTER (WHERE c.peak) AS peak_calls,
           percentile_cont(0.5) WITHIN GROUP (ORDER BY c.duration_ms) AS p50_latency_ms,
           percentile_cont(0.95) WITHIN GROUP (ORDER BY c.duration_ms) AS p95_latency_ms,
           coalesce(sum(c.tool_calls), 0) AS tool_calls
    FROM evals_llm_calls c WHERE c.swarm_id = s.id
) lc ON true;

-- Model x target over finished runs: the comparison table.
CREATE VIEW evals_model_target AS
SELECT r.model, r.target, bool_or(r.synthetic) AS synthetic, max(r.cutoff_valid::int)::boolean AS cutoff_valid,
       count(*) AS runs,
       count(*) FILTER (WHERE r.phase = 'done') AS completed,
       count(*) FILTER (WHERE r.known_found) AS found,
       avg(r.known_found::int) FILTER (WHERE r.known_found IS NOT NULL) AS detection_rate,
       avg(r.agents_found_known::float / nullif(r.discover_agents, 0)) AS agent_hit_rate,
       avg(r.duration_s) AS avg_duration_s, min(r.duration_s) AS min_duration_s, max(r.duration_s) AS max_duration_s,
       avg(r.first_known_finding_s) AS avg_first_known_s,
       avg(r.cost_usd) AS avg_cost_usd, sum(r.cost_usd) AS total_cost_usd,
       sum(r.cost_usd) / nullif(count(*) FILTER (WHERE r.known_found), 0) AS cost_per_find_usd,
       avg(r.calls) AS avg_calls, avg(r.input_tokens) AS avg_input_tokens, avg(r.output_tokens) AS avg_output_tokens,
       avg(r.groups) AS avg_distinct_findings, avg(r.confirmed) AS avg_confirmed,
       avg(r.false_positives) AS avg_false_positives,
       sum(r.discover_failed)::float / nullif(sum(r.discover_agents), 0) AS agent_failure_rate,
       sum(r.discover_turn_limit)::float / nullif(sum(r.discover_agents), 0) AS turn_limit_rate,
       sum(r.call_errors)::float / nullif(sum(r.calls), 0) AS call_error_rate,
       avg(r.p50_latency_ms) AS avg_p50_latency_ms, avg(r.p95_latency_ms) AS avg_p95_latency_ms
FROM evals_runs r
WHERE r.finished
GROUP BY r.model, r.target;

-- Model x target x scope: which scopes find the known bug, how often.
CREATE VIEW evals_scope_stats AS
SELECT r.model, r.target, a.scope,
       count(*) AS agents, count(DISTINCT a.swarm_id) AS runs,
       count(*) FILTER (WHERE a.findings > 0) AS agents_with_findings,
       count(*) FILTER (WHERE a.known_bug_findings > 0) AS agents_found_known,
       avg((a.known_bug_findings > 0)::int) AS known_hit_rate,
       avg(a.findings) AS avg_findings,
       count(*) FILTER (WHERE a.status = 'failed') AS failed,
       count(*) FILTER (WHERE a.hit_turn_limit) AS hit_turn_limit,
       avg(a.calls) AS avg_calls, avg(a.duration_s) AS avg_duration_s, avg(a.cost_usd) AS avg_cost_usd
FROM evals_agents a
JOIN evals_runs r ON r.id = a.swarm_id
WHERE a.phase = 'discover'
GROUP BY r.model, r.target, a.scope;

-- Calls, spend and errors per UTC day and model.
CREATE VIEW evals_daily_usage AS
SELECT date_trunc('day', c.started_at AT TIME ZONE 'UTC') AS day, c.provider, c.model,
       count(*) AS calls, count(*) FILTER (WHERE NOT c.ok) AS errors,
       count(*) FILTER (WHERE c.peak) AS peak_calls,
       sum(c.cost_usd) AS cost_usd, sum(c.input_tokens) AS input_tokens, sum(c.output_tokens) AS output_tokens
FROM evals_llm_calls c
GROUP BY 1, 2, 3;

-- Dashboards log in as a role that is a member of this one. The role is
-- cluster-wide; many schemas (one per test) may create it at once.
-- +goose StatementBegin
DO $$
BEGIN
    CREATE ROLE evals_reader NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE
    v text;
BEGIN
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO evals_reader', current_schema());
    FOREACH v IN ARRAY ARRAY['evals_targets', 'evals_target_models', 'evals_llm_calls', 'evals_tool_calls',
        'evals_groups', 'evals_findings', 'evals_agents', 'evals_phases', 'evals_runs',
        'evals_model_target', 'evals_scope_stats', 'evals_daily_usage'] LOOP
        EXECUTE format('GRANT SELECT ON %I TO evals_reader', v);
    END LOOP;
    GRANT EXECUTE ON FUNCTION evals_is_peak(text, text, timestamptz) TO evals_reader;
END
$$;
-- +goose StatementEnd

-- +goose Down

DROP VIEW evals_daily_usage, evals_scope_stats, evals_model_target, evals_runs, evals_phases,
    evals_agents, evals_findings, evals_groups, evals_tool_calls, evals_llm_calls;
DROP FUNCTION evals_is_peak(text, text, timestamptz);
DROP TABLE evals_target_models, evals_targets;
