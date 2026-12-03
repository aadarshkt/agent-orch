# agent-orch

A sandboxed runtime for running black-box AI agents against task sets at
scale, and seeing exactly why each run passed or failed.

- **Evaluate**: one YAML file declares tasks x agents x models x seeds. Every
  combination runs as an isolated trial and is graded; results land in a
  model-by-task matrix.
- **Observe**: agents reach models only through the platform's LLM gateway,
  so every model call (tokens, cost, latency, tool calls) is recorded without
  changing the agent.
- **Operate**: the same engine runs end-user workloads, such as a swarm of
  agents auditing a repository, with per-tenant isolation, budgets and fleet
  health.

What the platform is for, who it serves and how we know it works:
[docs/GOALS.md](docs/GOALS.md).

The project is mid-rebuild. The platform's core pieces are scaffolded with
their interfaces and spec tests, and are built step by step; see
[docs/BUILD_GUIDE.md](docs/BUILD_GUIDE.md).

## How it fits together

```
orch CLI / web UI
      |
      v
API (FastAPI) ---- Postgres: tenants, experiments, trials, grades, traces
      ^                     ^
      | leases              | LlmCall records
      |                     |
Runners (N hosts) ----> sandboxes (Docker, gVisor) ----> LLM gateway ----> providers
```

| Concept | What it is |
|---|---|
| Task | A prompt, an optional repo at a ref, and a `check` command |
| Runtime | A black-box agent harness image that follows the [harness contract](backend/src/runner/contract.py) |
| Agent | A runtime plus the models to try it with |
| Experiment | Tasks x agents x models x seeds, with a budget and limits |
| Trial | One sandboxed run of one combination; leased by a runner, graded, traced |

## Layout

```text
backend/
  src/config/       experiment file format and loader
  src/db/           schema (SQLAlchemy) and migrations (Alembic)
  src/tenancy/      API keys, secrets, auth, quotas
  src/experiments/  expansion into trials, submission
  src/runner/       harness contract, leases, the runner process
  src/sandbox/      hardened Docker sandbox
  src/gateway/      LLM gateway and pricing
  src/telemetry/    trace sink (events, model calls)
  src/graders/      graders (command, more later)
  src/api/          HTTP API
  src/cli/          the `orch` command
  docker/           example agent harness images
  examples/         runnable example experiments
  tests/            tests; tests/spec/ holds specs for unbuilt pieces
frontend/           Next.js UI: experiments, results matrix, trials, fleet
deploy/, infra/     single-host deployment and its AWS provisioning
```

## Run it locally

Requirements: Docker, Python 3.10+, Node.js 18+.

```bash
./dev.sh
```

That starts Postgres (port 5433), applies migrations, and runs the API
(8010), the LLM gateway (8020), a runner, and the frontend (3001).

Validate an experiment file (works today):

```bash
cd backend
PYTHONPATH=. venv/bin/python -m src.cli validate examples/hello/experiment.yaml
# hello: 2 tasks x 2 agent/model variants x 2 seeds = 8 trials
```

## Tests

```bash
cd backend
venv/bin/pip install -r requirements-dev.txt
venv/bin/python -m pytest
```

Spec tests for unbuilt pieces report as `xfail`. When you build a piece and
its specs pass, pytest fails on purpose (strict xfail) until you delete the
`xfail` marker, so the remaining work is always the list of xfails.
