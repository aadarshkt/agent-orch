#!/usr/bin/env python3
"""Writes the Grafana dashboards (provisioning/dashboards/*.json) for the eval
views in backend/internal/db/migrations/00005_evals.sql.

    python3 evals/grafana/build_dashboards.py

The JSON is generated so the SQL stays readable here; commit both. Grafana
reloads provisioned dashboards on its own within a few seconds.
"""
import json
import os

HERE = os.path.dirname(os.path.abspath(__file__))
OUT = os.path.join(HERE, "provisioning", "dashboards")
DS = {"type": "grafana-postgresql-datasource", "uid": "evals-pg"}

# Filters every dashboard with target/model/tenant variables applies to runs.
RUN_FILTER = "target IN (${target:sqlstring}) AND model IN (${model:sqlstring}) AND tenant IN (${tenant:sqlstring})"


class Layout:
    """Places panels left to right in a 24-column grid."""

    def __init__(self):
        self.x = self.y = self.row_h = 0
        self.next_id = 1

    def place(self, w, h):
        if self.x + w > 24:
            self.x, self.y, self.row_h = 0, self.y + self.row_h, 0
        pos = {"x": self.x, "y": self.y, "w": w, "h": h}
        self.x += w
        self.row_h = max(self.row_h, h)
        return pos

    def newline(self):
        if self.x:
            self.x, self.y, self.row_h = 0, self.y + self.row_h, 0

    def id(self):
        self.next_id += 1
        return self.next_id


def target(sql, fmt="table", ref="A"):
    return {"refId": ref, "datasource": DS, "rawSql": sql.strip(), "format": fmt,
            "rawQuery": True, "editorMode": "code"}


def override(field, **props):
    return {"matcher": {"id": "byName", "options": field},
            "properties": [{"id": k.replace("__", "."), "value": v} for k, v in props.items()]}


def link(title, url):
    return [{"title": title, "url": url, "targetBlank": url.startswith("${app_url}")}]


def color_text(mapping):
    """Value mappings that colour a text column's cells."""
    return [{"type": "value", "options": {k: {"color": c, "text": t, "index": i}
             for i, (k, (t, c)) in enumerate(mapping.items())}}]


BOOL_MAP = color_text({"true": ("yes", "green"), "false": ("no", "red")})
VERDICT_MAP = color_text({
    "known_bug": ("known bug (fix-sensitive)", "green"),
    "confirmed": ("confirmed, another bug", "blue"),
    "unconfirmed": ("unconfirmed (false positive)", "red"),
    "not_verified": ("not verified", "gray"),
})
COLOR_BG = {"type": "color-background", "mode": "basic"}


class Dashboard:
    def __init__(self, uid, title, description, time_from="now-90d"):
        self.uid, self.title, self.description = uid, title, description
        self.time_from = time_from
        self.panels, self.vars = [], []
        self.l = Layout()

    def var_query(self, name, label, sql, multi=True, include_all=True):
        self.vars.append({
            "type": "query", "name": name, "label": label, "datasource": DS,
            "query": sql, "definition": sql, "refresh": 2, "sort": 1,
            "multi": multi, "includeAll": include_all,
            "current": {"selected": True, "text": ["All"], "value": ["$__all"]} if include_all else {},
            "options": [],
        })

    def var_text(self, name, label, default):
        self.vars.append({"type": "textbox", "name": name, "label": label, "query": default,
                          "current": {"text": default, "value": default}, "hide": 0})

    def standard_vars(self):
        self.var_query("target", "Target", "SELECT DISTINCT target FROM evals_runs ORDER BY 1")
        self.var_query("model", "Model", "SELECT DISTINCT model FROM evals_runs ORDER BY 1")
        self.var_query("tenant", "Tenant", "SELECT DISTINCT tenant FROM evals_runs ORDER BY 1")
        self.var_text("app_url", "App URL (for report links)", "http://localhost:3001")

    def row(self, title):
        self.l.newline()
        self.panels.append({"type": "row", "title": title, "collapsed": False, "id": self.l.id(),
                            "gridPos": self.l.place(24, 1), "panels": []})
        self.l.newline()

    def _panel(self, kind, title, w, h, targets, description="", unit=None, decimals=None,
               overrides=(), options=None, custom=None, links=None, mappings=None, thresholds=None,
               min_=None, max_=None, transformations=None):
        defaults = {"custom": custom or {}}
        if unit:
            defaults["unit"] = unit
        if decimals is not None:
            defaults["decimals"] = decimals
        if links:
            defaults["links"] = links
        if mappings:
            defaults["mappings"] = mappings
        if thresholds:
            defaults["thresholds"] = {"mode": "absolute", "steps": thresholds}
        if min_ is not None:
            defaults["min"] = min_
        if max_ is not None:
            defaults["max"] = max_
        p = {"type": kind, "title": title, "description": description, "id": self.l.id(),
             "gridPos": self.l.place(w, h), "datasource": DS, "targets": targets,
             "fieldConfig": {"defaults": defaults, "overrides": list(overrides)},
             "options": options or {}}
        if transformations:
            p["transformations"] = transformations
        self.panels.append(p)
        return p

    def stat(self, title, sql, unit=None, w=4, h=4, description="", decimals=None, mappings=None,
             thresholds=None, color="value"):
        return self._panel("stat", title, w, h, [target(sql)], description, unit, decimals,
                           mappings=mappings, thresholds=thresholds or [{"color": "blue", "value": None}],
                           options={"reduceOptions": {"calcs": ["lastNotNull"], "fields": "/.*/", "values": False},
                                    "colorMode": color, "graphMode": "none", "textMode": "auto",
                                    "justifyMode": "auto", "orientation": "auto", "wideLayout": True})

    def table(self, title, sql, w=24, h=10, description="", overrides=(), sort=None):
        opts = {"showHeader": True, "cellHeight": "sm", "footer": {"show": False}}
        if sort:
            opts["sortBy"] = [{"displayName": sort[0], "desc": sort[1]}]
        return self._panel("table", title, w, h, [target(sql)], description, overrides=overrides,
                           options=opts, custom={"filterable": True, "align": "auto",
                                                 "cellOptions": {"type": "auto"}, "inspect": True})

    def bars(self, title, sql, x, unit=None, w=12, h=8, description="", stacked=False, horizontal=False,
             decimals=None, max_=None):
        return self._panel("barchart", title, w, h, [target(sql)], description, unit, decimals, max_=max_,
                           options={"xField": x, "orientation": "horizontal" if horizontal else "auto",
                                    "showValue": "auto", "stacking": "normal" if stacked else "none",
                                    "groupWidth": 0.7, "barWidth": 0.9, "xTickLabelRotation": -30,
                                    "xTickLabelSpacing": 0,
                                    "legend": {"showLegend": True, "displayMode": "list", "placement": "bottom"},
                                    "tooltip": {"mode": "multi", "sort": "none"}},
                           custom={"fillOpacity": 80, "lineWidth": 1, "gradientMode": "none"})

    def timeseries(self, title, sql, unit=None, w=12, h=8, description="", style="line", stacked=False,
                   fmt="time_series", thresholds=None, threshold_line=False):
        custom = {"drawStyle": style, "lineWidth": 2, "fillOpacity": 60 if style == "bars" else 10,
                  "pointSize": 6, "showPoints": "always" if style == "points" else "auto",
                  "spanNulls": True, "stacking": {"mode": "normal" if stacked else "none", "group": "A"}}
        if threshold_line:
            custom["thresholdsStyle"] = {"mode": "line+area"}
        return self._panel("timeseries", title, w, h, [target(sql, fmt)], description, unit, custom=custom,
                           thresholds=thresholds, min_=0 if style == "bars" else None,
                           options={"legend": {"showLegend": True, "displayMode": "table", "placement": "bottom",
                                               "calcs": ["sum", "max"]},
                                    "tooltip": {"mode": "multi", "sort": "desc"}})

    def text(self, title, content, w=24, h=3):
        self.panels.append({"type": "text", "title": title, "id": self.l.id(), "gridPos": self.l.place(w, h),
                            "options": {"mode": "markdown", "content": content}})

    def to_json(self):
        return {
            "uid": self.uid, "title": self.title, "description": self.description,
            "tags": ["evals", "agent-orch"], "timezone": "utc", "editable": True,
            "graphTooltip": 1, "schemaVersion": 39, "version": 1, "refresh": "1m",
            "time": {"from": self.time_from, "to": "now"},
            "templating": {"list": self.vars},
            "links": [{"type": "dashboards", "tags": ["evals"], "asDropdown": False, "title": "Evals",
                       "includeVars": False, "keepTime": False}],
            "panels": self.panels,
        }


RUN_LINK = "/d/evals-run/evals-run-detail?var-run=${__data.fields.id}&var-app_url=${app_url}&from=${__data.fields.from_ms}&to=${__data.fields.to_ms}"
REPORT_LINK = "${app_url}/swarms/${__data.fields.id}"


def runs_table_overrides():
    return [
        override("name", links=link("Run detail (Grafana)", RUN_LINK)),
        override("report", links=link("Full report (app)", REPORT_LINK), custom__width=90),
        override("known bug found", mappings=BOOL_MAP, custom__cellOptions=COLOR_BG),
        override("cutoff valid", mappings=BOOL_MAP, custom__cellOptions=COLOR_BG),
        override("duration", unit="s"), override("first known find", unit="s"),
        override("cost", unit="currencyUSD", decimals=3),
        override("agent hit rate", unit="percentunit", custom__cellOptions={"type": "gauge", "mode": "basic"},
                 min=0, max=1),
        override("id", custom__hidden=True), override("from_ms", custom__hidden=True),
        override("to_ms", custom__hidden=True),
    ]


RUNS_SQL = f"""
SELECT created_at AS "started", name, target, model, phase,
       known_found AS "known bug found", cutoff_valid AS "cutoff valid",
       agents_found_known::float / nullif(discover_agents, 0) AS "agent hit rate",
       discover_agents AS agents, discover_failed AS "agents failed", discover_turn_limit AS "turn limit",
       findings, groups AS "distinct", confirmed, known_bug_groups AS "known-bug groups",
       false_positives AS "false positives", duration_s AS duration, first_known_finding_s AS "first known find",
       cost_usd AS cost, calls, peak_calls AS "peak calls", call_errors AS "call errors",
       input_tokens AS "tokens in", output_tokens AS "tokens out", replicas, scope_count AS scopes,
       max_turns AS "max turns", runtime, 'open' AS report, id,
       (extract(epoch FROM created_at) * 1000 - 60000)::bigint AS from_ms,
       (extract(epoch FROM coalesce(finished_at, now())) * 1000 + 60000)::bigint AS to_ms
FROM evals_runs
WHERE {RUN_FILTER} AND $__timeFilter(created_at)
ORDER BY created_at DESC
"""


def overview():
    d = Dashboard("evals-overview", "Evals: overview",
                  "Every swarm run: what it found, what it cost, how long it took. Click a run for its detail.")
    d.standard_vars()
    F = f"WHERE {RUN_FILTER} AND $__timeFilter(created_at)"
    d.row("Headline")
    d.stat("Runs", f"SELECT count(*) FROM evals_runs {F}", w=3)
    d.stat("Known bug detection rate",
           f"SELECT avg(known_found::int) FROM evals_runs {F} AND known_found IS NOT NULL",
           "percentunit", w=4, description="Share of finished runs with a target fix where a confirmed PoC "
           "stops working at the fix.",
           thresholds=[{"color": "red", "value": None}, {"color": "orange", "value": 0.5}, {"color": "green", "value": 0.8}])
    d.stat("Agent hit rate",
           f"SELECT sum(agents_found_known)::float / nullif(sum(discover_agents), 0) FROM evals_runs {F} AND known_found IS NOT NULL",
           "percentunit", w=3, description="Share of discovery agents that reported the known bug.")
    d.stat("False positives", f"SELECT coalesce(sum(false_positives), 0) FROM evals_runs {F}", w=3,
           thresholds=[{"color": "green", "value": None}, {"color": "red", "value": 1}])
    d.stat("Spend", f"SELECT coalesce(sum(cost_usd), 0) FROM evals_runs {F}", "currencyUSD", w=3, decimals=2)
    d.stat("Model calls", f"SELECT coalesce(sum(calls), 0) FROM evals_runs {F}", "short", w=3)
    d.stat("Agents that failed",
           f"SELECT sum(discover_failed)::float / nullif(sum(discover_agents), 0) FROM evals_runs {F}",
           "percentunit", w=3,
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 0.05}, {"color": "red", "value": 0.2}])
    d.stat("Peak-rate calls", f"SELECT coalesce(sum(peak_calls), 0) FROM evals_runs {F}", w=2,
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}])

    d.row("Runs")
    d.table("Runs (click a name for its detail, 'open' for the full report)", RUNS_SQL, h=12,
            overrides=runs_table_overrides())

    d.row("Quality")
    d.bars("Detection rate by model and target", f"""
SELECT model || ' · ' || target AS pair, avg(known_found::int) AS "detection rate",
       avg(agents_found_known::float / nullif(discover_agents, 0)) AS "agent hit rate"
FROM evals_runs {F} AND known_found IS NOT NULL GROUP BY 1 ORDER BY 1""", "pair", "percentunit", max_=1)
    d.bars("Findings per run by model and target", f"""
SELECT model || ' · ' || target AS pair, avg(groups) AS "distinct findings", avg(confirmed) AS confirmed,
       avg(false_positives) AS "false positives", avg(known_bug_groups) AS "known-bug groups"
FROM evals_runs {F} AND finished GROUP BY 1 ORDER BY 1""", "pair")
    RUN_LABEL = "to_char(created_at, 'MM-DD HH24:MI') || ' ' || coalesce(nullif(split_part(model, '/', 2), ''), model) || ' · ' || target"
    d.bars("Known bug found, per run (1 = found)", f"""
SELECT {RUN_LABEL} AS run, known_found::int AS found, agents_found_known::float / nullif(discover_agents, 0) AS "agent hit rate"
FROM evals_runs {F} AND known_found IS NOT NULL ORDER BY created_at""", "run", w=12, max_=1)
    d.bars("Time to first known-bug report, per run", f"""
SELECT {RUN_LABEL} AS run, first_known_finding_s AS seconds
FROM evals_runs {F} AND first_known_finding_s IS NOT NULL ORDER BY created_at""", "run", "s", w=12)

    d.row("Cost and time")
    d.bars("Cost per run", f"""
SELECT {RUN_LABEL} AS run, cost_usd AS cost FROM evals_runs {F} AND finished ORDER BY created_at""",
           "run", "currencyUSD", w=8, decimals=3)
    d.bars("Duration per run", f"""
SELECT {RUN_LABEL} AS run, duration_s AS duration, first_known_finding_s AS "first known find"
FROM evals_runs {F} AND finished ORDER BY created_at""", "run", "s", w=8)
    d.bars("Model calls per run", f"""
SELECT {RUN_LABEL} AS run, calls, call_errors AS "failed calls", peak_calls AS "peak-rate calls"
FROM evals_runs {F} AND finished ORDER BY created_at""", "run", "short", w=8)

    d.row("Model x target comparison")
    d.table("Model x target (finished runs)", f"""
SELECT model, target, cutoff_valid AS "cutoff valid", runs, completed, found,
       detection_rate AS "detection rate", agent_hit_rate AS "agent hit rate",
       avg_first_known_s AS "first known find", avg_duration_s AS "avg duration",
       avg_cost_usd AS "avg cost", cost_per_find_usd AS "cost per find", total_cost_usd AS "total cost",
       avg_calls AS "avg calls", avg_distinct_findings AS "avg distinct", avg_confirmed AS "avg confirmed",
       avg_false_positives AS "avg false positives", agent_failure_rate AS "agent failure rate",
       turn_limit_rate AS "turn-limit rate", call_error_rate AS "call error rate",
       avg_p50_latency_ms AS "p50 latency", avg_p95_latency_ms AS "p95 latency"
FROM evals_model_target
WHERE target IN (${{target:sqlstring}}) AND model IN (${{model:sqlstring}})
ORDER BY target, model""", h=9, overrides=[
        override("cutoff valid", mappings=BOOL_MAP, custom__cellOptions=COLOR_BG),
        *[override(c, unit="percentunit", custom__cellOptions={"type": "gauge", "mode": "basic"}, min=0, max=1)
          for c in ("detection rate", "agent hit rate")],
        *[override(c, unit="percentunit") for c in ("agent failure rate", "turn-limit rate", "call error rate")],
        *[override(c, unit="s") for c in ("first known find", "avg duration")],
        *[override(c, unit="currencyUSD", decimals=3) for c in ("avg cost", "cost per find", "total cost")],
        *[override(c, unit="ms") for c in ("p50 latency", "p95 latency")],
    ])
    return d


def models():
    d = Dashboard("evals-models", "Evals: model comparison",
                  "Models side by side on the same targets: quality, cost, speed, reliability, scopes, tools.")
    d.standard_vars()
    W = "WHERE target IN (${target:sqlstring}) AND model IN (${model:sqlstring})"
    d.row("Quality")
    d.bars("Detection rate", f"SELECT model, avg(detection_rate) AS \"detection rate\", avg(agent_hit_rate) AS \"agent hit rate\" FROM evals_model_target {W} GROUP BY 1 ORDER BY 1",
           "model", "percentunit", w=8, max_=1)
    d.bars("Findings per run", f"SELECT model, avg(avg_distinct_findings) AS distinct, avg(avg_confirmed) AS confirmed, avg(avg_false_positives) AS \"false positives\" FROM evals_model_target {W} GROUP BY 1 ORDER BY 1",
           "model", w=8)
    d.bars("Time to first known-bug report", f"SELECT model, avg(avg_first_known_s) AS seconds FROM evals_model_target {W} GROUP BY 1 ORDER BY 1",
           "model", "s", w=8)
    d.row("Cost and speed")
    d.bars("Average cost per run", f"SELECT model, avg(avg_cost_usd) AS \"cost per run\", avg(cost_per_find_usd) AS \"cost per find\" FROM evals_model_target {W} GROUP BY 1 ORDER BY 1",
           "model", "currencyUSD", w=8, decimals=3)
    d.bars("Average duration per run", f"SELECT model, avg(avg_duration_s) AS duration FROM evals_model_target {W} GROUP BY 1 ORDER BY 1",
           "model", "s", w=8)
    d.bars("Model calls and tokens per run", f"SELECT model, avg(avg_calls) AS calls, avg(avg_output_tokens) / 1000 AS \"output tokens (k)\" FROM evals_model_target {W} GROUP BY 1 ORDER BY 1",
           "model", w=8)
    d.row("Reliability")
    d.bars("Agent failure and turn-limit rate", f"SELECT model, avg(agent_failure_rate) AS \"agents failed\", avg(turn_limit_rate) AS \"hit turn limit\", avg(call_error_rate) AS \"call errors\" FROM evals_model_target {W} GROUP BY 1 ORDER BY 1",
           "model", "percentunit", w=12)
    d.bars("Model call latency", f"SELECT model, avg(avg_p50_latency_ms) AS p50, avg(avg_p95_latency_ms) AS p95 FROM evals_model_target {W} GROUP BY 1 ORDER BY 1",
           "model", "ms", w=12)
    d.row("Scopes: which lens finds the known bug")
    d.table("Scope effectiveness (discovery agents)", f"""
SELECT model, target, scope, runs, agents, agents_found_known AS "found known bug",
       known_hit_rate AS "hit rate", agents_with_findings AS "reported anything", avg_findings AS "avg findings",
       failed, hit_turn_limit AS "turn limit", avg_calls AS "avg calls", avg_duration_s AS "avg duration",
       avg_cost_usd AS "avg cost"
FROM evals_scope_stats {W}
ORDER BY target, model, known_hit_rate DESC""", h=10, overrides=[
        override("hit rate", unit="percentunit", custom__cellOptions={"type": "gauge", "mode": "lcd"}, min=0, max=1),
        override("avg duration", unit="s"), override("avg cost", unit="currencyUSD", decimals=4)])
    d.bars("Hit rate by scope", f"SELECT scope || ' · ' || model || ' · ' || target AS scope, known_hit_rate AS \"hit rate\" FROM evals_scope_stats {W} ORDER BY 1",
           "scope", "percentunit", w=24, max_=1)
    d.row("Tools: what agents do")
    d.bars("Tool calls per run, by model", f"""
SELECT tc.tool || ' · ' || tc.model AS tool, count(*)::float / count(DISTINCT tc.swarm_id) AS "calls per run"
FROM evals_tool_calls tc JOIN evals_runs r ON r.id = tc.swarm_id
WHERE r.{RUN_FILTER.replace(' AND ', ' AND r.')}
GROUP BY tc.tool, tc.model ORDER BY 2 DESC LIMIT 40""", "tool", w=24, h=9)
    d.table("Agent behaviour per phase", f"""
SELECT r.model, a.phase, count(*) AS trials, avg(a.calls) AS "avg calls", avg(a.duration_s) AS "avg duration",
       avg(a.cost_usd) AS "avg cost", avg(a.findings) AS "avg findings",
       avg((a.status = 'failed')::int) AS "failure rate", avg(a.hit_turn_limit::int) AS "turn-limit rate",
       avg(a.queued_s) AS "avg queued"
FROM evals_agents a JOIN evals_runs r ON r.id = a.swarm_id
WHERE r.{RUN_FILTER.replace(' AND ', ' AND r.')}
GROUP BY 1, 2 ORDER BY 1, 2""", h=8, overrides=[
        *[override(c, unit="s") for c in ("avg duration", "avg queued")],
        override("avg cost", unit="currencyUSD", decimals=4),
        *[override(c, unit="percentunit") for c in ("failure rate", "turn-limit rate")]])
    return d


def run_detail():
    d = Dashboard("evals-run", "Evals: run detail",
                  "One swarm run: config, phases, every agent, every finding, model calls over time.",
                  time_from="now-24h")
    d.var_query("run", "Run", """
SELECT name || ' · ' || model || ' · ' || to_char(created_at, 'YYYY-MM-DD HH24:MI') AS __text, id::text AS __value
FROM evals_runs ORDER BY created_at DESC""", multi=False, include_all=False)
    d.var_text("app_url", "App URL (for report links)", "http://localhost:3001")
    R = "WHERE id = '${run}'"
    S = "WHERE swarm_id = '${run}'"
    d.text("Links", "**[Open the full report in the app](${app_url}/swarms/${run})**  ·  "
           "Set the time range to the run's (the overview's run links do this).", h=3)
    d.row("Outcome")
    d.stat("Phase", f"SELECT phase FROM evals_runs {R}", w=3,
           mappings=color_text({"done": ("done", "green"), "failed": ("failed", "red"),
                                "cancelled": ("cancelled", "orange")}))
    d.stat("Known bug", f"SELECT CASE known_found WHEN true THEN 'FOUND' WHEN false THEN 'missed' ELSE 'n/a' END FROM evals_runs {R}", w=3,
           mappings=color_text({"FOUND": ("FOUND", "green"), "missed": ("missed", "red"), "n/a": ("n/a", "gray")}))
    d.stat("Cutoff valid", f"SELECT coalesce(cutoff_valid::text, 'unknown') FROM evals_runs {R}", w=3,
           mappings=color_text({"true": ("valid", "green"), "false": ("not valid", "red"), "unknown": ("unknown", "orange")}),
           description="Whether the model's training cutoff is before the bug went public (benchmarks/*/target.yaml).")
    d.stat("Agents that found it", f"SELECT agents_found_known || ' of ' || discover_agents FROM evals_runs {R}", w=3)
    d.stat("Distinct findings", f"SELECT groups FROM evals_runs {R}", w=2)
    d.stat("Confirmed", f"SELECT confirmed FROM evals_runs {R}", w=2)
    d.stat("False positives", f"SELECT false_positives FROM evals_runs {R}", w=2,
           thresholds=[{"color": "green", "value": None}, {"color": "red", "value": 1}])
    d.stat("First known find", f"SELECT first_known_finding_s FROM evals_runs {R}", "s", w=3)
    d.stat("Agents failed", f"SELECT discover_failed FROM evals_runs {R}", w=3,
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}])
    d.stat("Duration", f"SELECT duration_s FROM evals_runs {R}", "s", w=4)
    d.stat("Cost", f"SELECT cost_usd FROM evals_runs {R}", "currencyUSD", w=4, decimals=3)
    d.stat("Model calls", f"SELECT calls FROM evals_runs {R}", w=4)
    d.stat("Peak-rate calls", f"SELECT peak_calls FROM evals_runs {R}", w=4,
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}])
    d.stat("Tokens in / out", f"SELECT round(input_tokens / 1e6, 2) || 'M / ' || round(output_tokens / 1e3) || 'k' FROM evals_runs {R}", w=4)
    d.stat("p50 / p95 latency", f"SELECT round((p50_latency_ms / 1000)::numeric, 1) || ' s / ' || round((p95_latency_ms / 1000)::numeric, 1) || ' s' FROM evals_runs {R}", w=4)

    d.row("Configuration")
    d.table("Run configuration", f"""
SELECT key AS setting, value FROM evals_runs r, jsonb_each_text(to_jsonb(r)) {R.replace('id', 'r.id')}
AND key IN ('name', 'tenant', 'target', 'difficulty', 'synthetic', 'repo', 'commit', 'fixed_commit', 'model',
            'verify_model', 'model_cutoff', 'runtime', 'image', 'replicas', 'scope_count', 'scopes', 'max_turns',
            'trial_timeout_s', 'network', 'created_at', 'finished_at', 'error')
ORDER BY key""", w=10, h=12)
    d.table("Phases", f"""
SELECT phase, trials, succeeded, failed, timed_out AS "timed out", hit_turn_limit AS "turn limit", cancelled,
       wall_s AS "wall time", avg_trial_s AS "avg trial", p90_trial_s AS "p90 trial",
       cost_usd AS cost, calls, findings
FROM evals_phases {S}
ORDER BY array_position(ARRAY['discover', 'verify', 'replay'], phase::text)""", w=14, h=6, overrides=[
        *[override(c, unit="s") for c in ("wall time", "avg trial", "p90 trial")],
        override("cost", unit="currencyUSD", decimals=4)])
    d.bars("Discovery agents by scope", f"""
SELECT scope, count(*) AS agents, sum((findings > 0)::int) AS "reported", sum((known_bug_findings > 0)::int) AS "found known bug",
       sum((status = 'failed')::int) AS failed
FROM evals_agents {S} AND phase = 'discover' GROUP BY scope ORDER BY scope""", "scope", w=14, h=6)

    d.row("Agents")
    d.table("Every agent (click an id for its logs and transcript)", f"""
SELECT phase, task, replica, status, failure_kind AS failure, exit_code AS "exit", hit_turn_limit AS "turn limit",
       calls, duration_s AS duration, queued_s AS queued, cost_usd AS cost, input_tokens AS "tokens in",
       output_tokens AS "tokens out", findings, known_bug_findings AS "known bug", attempts, error, id
FROM evals_agents {S}
ORDER BY array_position(ARRAY['discover', 'verify', 'replay'], phase::text), task, replica""", h=12, overrides=[
        override("id", links=link("Trial page (app)", "${app_url}/trials/${__value.raw}")),
        override("status", mappings=color_text({"succeeded": ("succeeded", "green"), "failed": ("failed", "red"),
                                                "running": ("running", "blue"), "cancelled": ("cancelled", "orange")}),
                 custom__cellOptions=COLOR_BG),
        override("turn limit", mappings=BOOL_MAP),
        *[override(c, unit="s") for c in ("duration", "queued")],
        override("cost", unit="currencyUSD", decimals=4)])

    d.row("Findings")
    d.table("Distinct findings and verdicts", f"""
SELECT verdict, title, cwe, severity, file || ':' || coalesce(line_start::text, '') || '-' || coalesce(line_end::text, '') AS location,
       reports, agents, scopes, poc_files AS "PoC files", confirmed, fixed_replay_passed AS "PoC works at fix", id
FROM evals_groups {S}
ORDER BY array_position(ARRAY['known_bug', 'confirmed', 'unconfirmed', 'not_verified'], verdict), reports DESC""",
            h=9, overrides=[
        override("verdict", mappings=VERDICT_MAP, custom__cellOptions=COLOR_BG, custom__width=220),
        override("id", custom__hidden=True)])
    d.table("Every report", f"""
SELECT seconds_after_start AS "after", scope, replica, verdict, in_target_file AS "in bug's file", title, cwe, severity,
       file || ':' || coalesce(line_start::text, '') AS location, group_title AS "merged into", trial_id
FROM evals_findings {S}
ORDER BY created_at""", h=10, overrides=[
        override("after", unit="s"),
        override("verdict", mappings=VERDICT_MAP, custom__cellOptions=COLOR_BG),
        override("in bug's file", mappings=BOOL_MAP),
        override("trial_id", links=link("Trial page (app)", "${app_url}/trials/${__value.raw}"))])

    d.row("Model calls over time")
    d.timeseries("Calls per minute, by phase", f"""
SELECT date_trunc('minute', started_at) AS time, phase AS metric, count(*) AS value
FROM evals_llm_calls {S} GROUP BY 1, 2 ORDER BY 1""", "short", w=12, style="bars", stacked=True)
    d.timeseries("Cumulative cost", f"""
SELECT started_at AS time, sum(cost_usd) OVER (ORDER BY started_at, id) AS "cost"
FROM evals_llm_calls {S} ORDER BY 1""", "currencyUSD", w=12, fmt="table")
    d.timeseries("Call latency", f"""
SELECT started_at AS time, phase AS metric, duration_ms AS value
FROM evals_llm_calls {S} ORDER BY 1""", "ms", w=12, style="points")
    d.timeseries("Input tokens per call (context growth)", f"""
SELECT started_at AS time, coalesce(scope, phase) AS metric, input_tokens AS value
FROM evals_llm_calls {S} ORDER BY 1""", "short", w=12, style="points")
    d.timeseries("Findings reported over time, by scope", f"""
SELECT date_trunc('minute', created_at) AS time, scope AS metric, count(*) AS value
FROM evals_findings {S} GROUP BY 1, 2 ORDER BY 1""", "short", w=12, style="bars", stacked=True)
    d.bars("Tools used", f"""
SELECT tool, count(*) AS calls FROM evals_tool_calls {S} GROUP BY tool ORDER BY 2 DESC LIMIT 25""",
           "tool", w=12, horizontal=True)
    d.table("Failed model calls", f"""
SELECT started_at, phase, scope, status_code AS status, duration_ms AS duration, error
FROM evals_llm_calls {S} AND NOT ok ORDER BY started_at""", h=7, overrides=[override("duration", unit="ms")])
    return d


def cost():
    d = Dashboard("evals-cost", "Evals: cost and usage",
                  "Spend, requests against daily free limits, peak-rate usage, errors and latency, per day and model.")
    d.var_query("model", "Model", "SELECT DISTINCT model FROM evals_daily_usage ORDER BY 1")
    M = "WHERE model IN (${model:sqlstring}) AND $__timeFilter(day)"
    d.row("Spend")
    d.stat("Spend in range", f"SELECT coalesce(sum(cost_usd), 0) FROM evals_daily_usage {M}", "currencyUSD", w=6, decimals=2)
    d.stat("Calls in range", f"SELECT coalesce(sum(calls), 0) FROM evals_daily_usage {M}", w=6)
    d.stat("Peak-rate calls in range", f"SELECT coalesce(sum(peak_calls), 0) FROM evals_daily_usage {M}", w=6,
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}],
           description="DeepSeek calls billed at peak rates (Mon-Fri 01-04 and 06-10 UTC). Zero with OFF_PEAK_ONLY=true.")
    d.stat("Failed calls in range", f"SELECT coalesce(sum(errors), 0)::float / nullif(sum(calls), 0) FROM evals_daily_usage {M}",
           "percentunit", w=6)
    d.timeseries("Spend per day, by model", f"""
SELECT day AS time, model AS metric, cost_usd AS value FROM evals_daily_usage {M} ORDER BY 1""",
                 "currencyUSD", w=12, style="bars", stacked=True)
    d.timeseries("Cumulative spend", f"""
SELECT day AS time, sum(sum(cost_usd)) OVER (ORDER BY day) AS spend
FROM evals_daily_usage {M} GROUP BY day ORDER BY 1""", "currencyUSD", w=12, fmt="table")
    d.row("Requests and limits")
    d.timeseries("Calls per day, by model (free models allow 1,000 a day)", f"""
SELECT day AS time, model AS metric, calls AS value FROM evals_daily_usage {M} ORDER BY 1""", "short", w=12,
                 style="bars", stacked=True, thresholds=[{"color": "green", "value": None}, {"color": "red", "value": 1000}],
                 threshold_line=True)
    d.timeseries("Peak vs off-peak calls per day", f"""
SELECT day AS time, 'peak' AS metric, sum(peak_calls) AS value FROM evals_daily_usage {M} GROUP BY 1
UNION ALL
SELECT day, 'off-peak', sum(calls - peak_calls) FROM evals_daily_usage {M} GROUP BY 1 ORDER BY 1""",
                 "short", w=12, style="bars", stacked=True)
    d.timeseries("Calls per hour of day (UTC), last runs", f"""
SELECT date_trunc('hour', started_at) AS time, CASE WHEN peak THEN 'peak' ELSE 'off-peak' END AS metric, count(*) AS value
FROM evals_llm_calls WHERE model IN (${{model:sqlstring}}) AND $__timeFilter(started_at) GROUP BY 1, 2 ORDER BY 1""",
                 "short", w=24, style="bars", stacked=True)
    d.row("Tokens, errors, latency")
    d.timeseries("Tokens per day", f"""
SELECT day AS time, model || ' in' AS metric, input_tokens AS value FROM evals_daily_usage {M}
UNION ALL SELECT day, model || ' out', output_tokens FROM evals_daily_usage {M} ORDER BY 1""", "short", w=8, style="bars", stacked=True)
    d.timeseries("Failed calls per day", f"""
SELECT day AS time, model AS metric, errors AS value FROM evals_daily_usage {M} ORDER BY 1""", "short", w=8, style="bars", stacked=True)
    d.timeseries("p95 latency per day", f"""
SELECT date_trunc('day', started_at) AS time, model AS metric,
       percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) AS value
FROM evals_llm_calls WHERE model IN (${{model:sqlstring}}) AND $__timeFilter(started_at) GROUP BY 1, 2 ORDER BY 1""",
                 "ms", w=8)
    d.table("Spend by model and phase", f"""
SELECT model, phase, count(*) AS calls, sum(cost_usd) AS cost, sum(input_tokens) AS "tokens in",
       sum(output_tokens) AS "tokens out", sum(peak::int) AS "peak calls"
FROM evals_llm_calls WHERE model IN (${{model:sqlstring}}) AND $__timeFilter(started_at)
GROUP BY 1, 2 ORDER BY 1, array_position(ARRAY['discover', 'verify', 'replay'], phase::text)""", h=8,
            overrides=[override("cost", unit="currencyUSD", decimals=4)])
    return d


def main():
    os.makedirs(OUT, exist_ok=True)
    for build in (overview, models, run_detail, cost):
        d = build()
        path = os.path.join(OUT, d.uid + ".json")
        with open(path, "w") as f:
            json.dump(d.to_json(), f, indent=1)
            f.write("\n")
        print(path)


if __name__ == "__main__":
    main()
