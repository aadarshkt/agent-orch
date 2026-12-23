# Evals

Every swarm run is already stored in Postgres: its config, every agent, every
finding and verdict, and every model call with its tokens, cost and latency.
The eval layer turns that into comparisons, in two parts:

- **SQL views** (`backend/internal/db/migrations/00005_evals.sql`), all named
  `evals_*`, which any tool can query.
- **Grafana dashboards** over those views (`evals/grafana`), versioned in
  this repo.

Nothing is copied or exported, so a run shows up as soon as it starts.

## Start

```bash
cd backend
./bin/orch admin migrate                 # creates the evals_* views
./bin/orch admin evals-sync              # loads benchmarks/*/target.yaml
cd .. && ./evals/grafana/up.sh           # http://localhost:3002
```

- Viewing needs no login. The admin password is in `evals/grafana/.env`
  (generated, gitignored).
- `RENDERER=1 ./evals/grafana/up.sh` also starts the image renderer, for PNG
  export of panels and dashboards.
- `./evals/grafana/up.sh down` stops Grafana. Dashboards and data stay.
- Rerun `evals-sync` whenever a `target.yaml` changes.

## Dashboards

**Evals: overview**
- Headline numbers: detection rate, agent hit rate, false positives, spend,
  calls, failed agents, peak-rate calls.
- Every run in a table. The name opens its Grafana detail, and "open" opens
  the full report in the app.
- One bar per run for found or missed, time to first find, cost, duration and
  calls.
- The model × target table.

**Evals: model comparison**
- Models side by side on quality, cost, speed and reliability (failed agents,
  turn limits, call errors, latency).
- Which scopes find the known bug, per model and target.
- Which tools agents call, and how agents behave in each phase.

**Evals: run detail**
- One run: outcome, configuration and phases.
- Every agent, linking to its trial page (logs and transcript).
- Every distinct finding with its verdict, and every individual report.
- Calls per minute, cumulative cost, latency, context growth per call,
  findings over time, tools used, failed calls.

**Evals: cost and usage**
- Spend per day and cumulative.
- Calls per day against the 1,000-a-day free limit.
- Peak vs off-peak calls, tokens, errors and p95 latency per day.
- Spend by model and phase.

All dashboards filter by target, model and tenant (cost and usage by model
only). The `App URL` box sets where report links point; the frontend runs at
http://localhost:3001 under `./dev.sh`.

## What the numbers mean

- **Known bug found** (`known_found`): the run finished, and some confirmed
  finding's PoC works at the vulnerable commit but not at the fix. Read the
  PoC before trusting it: a PoC for a related bug that the same fix happens to
  stop also counts.
- **Detection rate:** the share of finished runs that found the known bug.
- **Agent hit rate:** the share of discovery agents that reported the known
  bug, which shows how robustly it is found.
- **Cutoff valid:** whether the model's training cutoff is before the bug went
  public, from `target.yaml`. Only cutoff-valid runs can show the model found
  the bug rather than recalled it. Synthetic targets are valid for every model.
- **Verdicts:**
  - `known_bug`: confirmed, and the PoC stops at the fix.
  - `confirmed`: confirmed, but the PoC still works at the fix, so it is
    another bug.
  - `unconfirmed`: the PoC didn't work at the vulnerable commit; counted as a
    false positive.
  - `not_verified`: no verdict yet.
- **Turn limit:** a Command Code agent ran out of turns (`CMD_MAX_TURNS`).
- **Peak calls:** DeepSeek calls billed at double the price (Mon–Fri 01–04
  and 06–10 UTC). This should stay at 0 with `OFF_PEAK_ONLY=true`.

## Adding a target

Create `backend/benchmarks/<name>/target.yaml` (see `mail-parser` for a real
CVE, `toy` for a synthetic bug), then rerun `evals-sync`.

- `repo_path` must be the `target.repo` of the swarm files that run it; that
  is how runs are matched to targets.
- List each model you score on it under `models:`, with its cutoff and
  whether it is valid.

## Querying directly

```sql
SELECT model, target, runs, detection_rate, avg_cost_usd, avg_duration_s, avg_false_positives
FROM evals_model_target ORDER BY target, model;
```

| View | One row per |
|---|---|
| `evals_runs` | swarm, with ~50 columns |
| `evals_phases` | swarm phase |
| `evals_agents` | trial (agent), in any phase |
| `evals_groups` | distinct finding, with its verdict |
| `evals_findings` | report an agent made |
| `evals_llm_calls` | model call |
| `evals_tool_calls` | tool call |
| `evals_model_target` | model × target |
| `evals_scope_stats` | model × target × scope |
| `evals_daily_usage` | UTC day × model |

## Security

Grafana logs in as `evals_grafana`, which belongs to `evals_reader`.

- That role can read the `evals_*` objects only. It is refused on `secrets`,
  `api_keys`, `gateway_keys`, `llm_calls` and every other table, and it cannot
  write.
- The views show every tenant's runs, so give Grafana access only to people
  who may see all of them.
- `up.sh` binds Grafana to 127.0.0.1.

## Why Grafana and SQL

Eval libraries such as Inspect, promptfoo or Braintrust run prompts and score
the answers. Here the platform does that already: it runs the swarm, and
replay at both commits is the grader. What was missing was comparing results
across runs, models and targets, so this layer stores nothing new and reads
what the platform already records. If a library is adopted later, it can read
the same views.
