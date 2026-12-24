-- false_positives in evals_runs counted every group without a confirmation
-- (groups - confirmed), so a group whose verify trial timed out or failed
-- (confirmed IS NULL, verdict not_verified) showed up as a false positive.
-- It now counts only groups verification rejected (confirmed IS FALSE, verdict
-- unconfirmed), and the new column unverified counts the ones it never
-- decided. Both stay NULL until the swarm is done.

-- +goose Up
CREATE OR REPLACE VIEW evals_runs AS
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
       CASE WHEN s.phase = 'done' THEN gr.unconfirmed END AS false_positives,
       CASE WHEN s.phase = 'done' AND s.spec->'target'->>'fixed_commit' <> '' THEN gr.known_bug_groups > 0 END AS known_found,
       fd.first_finding_s, fd.first_known_finding_s,
       CASE WHEN gr.confirmed > 0 THEN ag.cost_usd / gr.confirmed END AS cost_per_confirmed,
       -- model calls
       lc.errors AS call_errors, lc.peak_calls, lc.p50_latency_ms, lc.p95_latency_ms, lc.tool_calls,
       '/swarms/' || s.id AS report_path,
       -- appended (CREATE OR REPLACE VIEW only adds columns at the end)
       CASE WHEN s.phase = 'done' THEN gr.unverified END AS unverified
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
           count(*) FILTER (WHERE g.confirmed IS FALSE) AS unconfirmed,
           count(*) FILTER (WHERE g.confirmed IS NULL) AS unverified,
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

-- +goose Down

-- Old formula. unverified stays: a replaced view can't drop columns, and
-- 00005's Down drops the view anyway.
CREATE OR REPLACE VIEW evals_runs AS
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
       '/swarms/' || s.id AS report_path,
       -- appended (CREATE OR REPLACE VIEW only adds columns at the end)
       CASE WHEN s.phase = 'done' THEN gr.unverified END AS unverified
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
           count(*) FILTER (WHERE g.confirmed IS FALSE) AS unconfirmed,
           count(*) FILTER (WHERE g.confirmed IS NULL) AS unverified,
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
