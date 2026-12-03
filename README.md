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
API (Go) -------- Postgres: tenants, experiments, trials, grades, traces
      ^                     ^
      | leases              | LlmCall records
      |                     |
Runners (N hosts) ----> sandboxes (Docker, gVisor) ----> LLM gateway ----> providers
```

| Concept | What it is |
|---|---|
| Task | A prompt, an optional repo at a ref, and a `check` command |
| Runtime | A black-box agent harness image that follows the [harness contract](backend/internal/runner/contract.go) |
| Agent | A runtime plus the models to try it with |
| Experiment | Tasks x agents x models x seeds, with a budget and limits |
| Trial | One sandboxed run of one combination; leased by a runner, graded, traced |

## Layout

The backend is Go: one module in `backend/`, four binaries in `cmd/`, and
the packages they share in `internal/`.

```text
backend/
  cmd/api/                   the HTTP API
  cmd/gateway/               the LLM gateway
  cmd/runner/                the runner (one per host)
  cmd/orch/                  the `orch` command
  internal/config/           experiment file format and loader
  internal/db/               schema (SQL migrations, goose) and row types
  internal/tenancy/          API keys, secrets, auth, quotas
  internal/experiments/      expansion into trials, submission
  internal/runner/           harness contract, leases, the runner loop
  internal/sandbox/          hardened Docker sandbox
  internal/gateway/          LLM gateway and pricing
  internal/telemetry/        trace sink (events, model calls)
  internal/graders/          graders (command, more later)
  internal/api/              HTTP routes and response shapes
  internal/gitfetch/         task repos checked out at a ref
  internal/storage/          artifact store (local disk or S3)
  spec/                      specs for the pieces still to build
  docker/                    example agent harness images
  examples/                  runnable example experiments
frontend/                    Next.js UI: experiments, results matrix, trials, fleet
deploy/, infra/              single-host deployment and its AWS provisioning
```

## Run it locally

Requirements: Docker, Go 1.26+, Node.js 18+.

```bash
./dev.sh
```

That starts Postgres (port 5433), builds the backend into `backend/bin`,
applies migrations, and runs the API (8010), the LLM gateway (8020), a
runner, and the frontend (3001).

Validate an experiment file (works today):

```bash
cd backend
go run ./cmd/orch validate examples/hello/experiment.yaml
# hello: 2 tasks x 2 agent/model variants x 2 seeds = 8 trials
```

## Tests

```bash
cd backend
go test ./...
```

Specs for unbuilt pieces live in `backend/spec/` and report as SKIP with the
build step that makes them pass; `go test ./spec/ -v` lists them. Once a
piece is built, its specs run for real. The Postgres specs need
`TEST_DATABASE_URL` (see `backend/internal/db/dbtest`); without it they skip.
