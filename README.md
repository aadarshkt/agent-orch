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

**New here, or on a new machine? Start with [docs/HANDOFF.md](docs/HANDOFF.md).**

What the platform is for, who it serves and how we know it works:
[docs/GOALS.md](docs/GOALS.md).

The core is built (all 15 steps of [docs/BUILD_GUIDE.md](docs/BUILD_GUIDE.md)):
experiments run end to end in sandboxes, are graded and shown in a results
matrix; model traffic goes through a recording, budget-enforcing gateway;
leases are fair across tenants and survive runner crashes; tenants are
isolated by API keys, encrypted secrets and row-level security. What comes
next is the guide's "After the core" list.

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
  internal/swarm/            security swarms: findings, dedup, phases, controller
  internal/api/              HTTP routes and response shapes
  internal/gitfetch/         task repos checked out at a ref
  internal/storage/          artifact store (local disk or S3)
  spec/                      the build guide's spec tests
  bench/                     the step 15 measurements and their first numbers
  scripts/                   the gateway-only Docker network
  docker/                    example agent harness images
  examples/                  runnable example experiments
  benchmarks/                benchmark targets: known bugs, pinned commits, results
  internal/offpeak/          DeepSeek peak hours (OFF_PEAK_ONLY)
evals/                       eval views' dashboards (Grafana); see evals/README.md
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

`dev.sh` also creates the `gateway-only` sandbox network
(`backend/scripts/gateway-network.sh`). `backend/.env` needs
`API_KEY_PEPPER` and `SECRETS_MASTER_KEY` (see `backend/.env.example`).

Run the hello experiment (8 trials, no model, no network):

```bash
cd backend
docker build --platform linux/amd64 \
  -t ghcr.io/aadarshkt/agent-orch-test-cli:latest docker/test-agent
go run ./cmd/orch admin bootstrap acme you@example.com   # prints an API key once
export ORCH_API_KEY=ak_...
go run ./cmd/orch run examples/hello/experiment.yaml --follow
```

`greet` passes in every cell of the matrix and `greet-fail` fails in every
cell, while every trial ends `succeeded`: the agent's exit code says it
finished, the grader says whether it was right. Paste the key into the web
UI's Settings page to see the same results there.

For a real model, store a provider key for the tenant and run the
OpenRouter example (one free-model trial through a `gateway-only` sandbox):

```bash
go run ./cmd/orch admin set-secret acme OPENROUTER_API_KEY < openrouter-key.txt
docker build --platform linux/amd64 -t agent-orch-openrouter:latest docker/openrouter-agent
go run ./cmd/orch run examples/openrouter/experiment.yaml --follow
go run ./cmd/orch logs <trial-id>
```

Other commands: `orch status <experiment>`, `orch cancel <experiment>`,
`orch admin set-limits <tenant> --monthly-budget 50 --max-concurrent 20`.

## Security swarms

The first goal in [docs/GOALS.md](docs/GOALS.md): many agents audit one
repository at one commit, and every finding is checked with a proof of concept.
A swarm is one YAML file (`kind: swarm`, see `backend/internal/config/swarm.go`)
and runs as three ordinary experiments:

1. **discover**: one task per scope (path traversal, injection, ...), each run
   `replicas` times. Agents write `out/findings.json`.
2. **verify**: findings are deduplicated (same file, same vulnerability class,
   nearby lines), and one agent per distinct finding writes `out/poc/run.sh`,
   which exits 0 only if the vulnerability triggers.
3. **replay**: each PoC reruns with no model and no network, in a clean
   checkout of `target.commit` and, when set, of `target.fixed_commit`.

The report counts confirmed findings, false positives and cost per confirmed
finding. With a `fixed_commit`, "known vulnerability found" means a confirmed
PoC stops working at the fix.

Try the whole pipeline for $0 with the model-free fake agent and a toy repo:

```bash
cd backend
./examples/swarm/toy/make-repo.sh            # /tmp/agent-orch-toy-repo
docker build -t agent-orch-swarm-fake:latest docker/swarm-fake-agent
go run ./cmd/orch swarm run examples/swarm/toy/swarm.yaml --follow
```

Expected: 6 findings, 3 distinct, 1 confirmed (`toyfiles/store.py`), 2 false
positives, known vulnerability found. Or open **Swarms → New swarm** in the
web UI and start from the same preset.

Real agents (images in `backend/docker/`, presets in the UI, examples in
`backend/examples/swarm/toy/`). Every one reaches its models only through the
gateway, so calls are traced and metered and real keys stay out of the sandbox:

| Harness | Image | Free models | Key (tenant secret) |
| --- | --- | --- | --- |
| Claude Code | `claude-code-agent` | none | `ANTHROPIC_API_KEY` |
| opencode | `opencode-agent` | `opencode/big-pickle`, `opencode/<id>-free` (OpenCode Zen) | none for free Zen models; `OPENCODE_API_KEY` for paid ones, `OPENROUTER_API_KEY` for `openrouter/...:free` |
| Command Code | `commandcode-agent` | e.g. `deepseek/deepseek-v4.1-flash` (paid, cheap), or free ids ending in `:free` such as `beam-contributor:free` | `COMMAND_CODE_API_KEY` (the account needs $1 of credits, even for free models) |

```bash
docker build -t agent-orch-opencode:latest docker/opencode-agent
go run ./cmd/orch swarm run examples/swarm/toy/swarm-opencode.yaml --follow

docker build -t agent-orch-commandcode:latest docker/commandcode-agent
go run ./cmd/orch admin set-secret <tenant> COMMAND_CODE_API_KEY < key.txt
go run ./cmd/orch swarm run examples/swarm/toy/swarm-commandcode.yaml --follow
```

### Self-hosted models

The gateway can send model calls to your own OpenAI-compatible server
(Ollama, vLLM, llama.cpp, LM Studio, SGLang), so no code or prompt leaves
your network. Start the gateway with its base URL:

```bash
LOCAL_LLM_BASE_URL=http://localhost:11434/v1   # Ollama; vLLM: http://host:8000/v1
LOCAL_LLM_API_KEY=...                           # optional; most servers need none
```

Agents then use `<gateway>/local/v1` as their OpenAI base URL (chat
completions, Responses, `/messages` where the server serves it, and
`GET /models`). Calls are traced like any other and cost $0; list a model
under `local:` in `pricing.yaml` to track an internal rate. Until
`LOCAL_LLM_BASE_URL` is set, `/local` answers 503.

The gateway itself has to reach the provider (opencode.ai, api.commandcode.ai,
openrouter.ai); a corporate proxy that blocks one shows up as upstream 403s in
the trial's model calls. A real target needs an image that extends the agent
image with the repo's dependencies, because the sandbox can only reach the
gateway.

Other commands: `orch swarm status <id>`, `orch swarm report <id> [--json]`,
`orch swarm cancel <id>`.

To compare runs across models, targets, cost and time, see
[evals/README.md](evals/README.md): SQL views over everything a run records,
and Grafana dashboards on them (`./evals/grafana/up.sh`).

## Known security gaps

**`no-new-privileges` is dropped on the current dev machine** (since
2026-12-21). It runs snap-packaged Docker, where every container started with
`--security-opt=no-new-privileges` dies with `exec ...: operation not
permitted`, so no sandbox and no gateway relay could start.

- **How:** `SANDBOX_NO_NEW_PRIVILEGES=false` in `backend/.env`, which is not
  committed. The flag stays on by default everywhere else; never set this in a
  deployment.
- **What is lost:** a setuid binary in an agent image can change the process's
  user id. `--cap-drop=ALL`, the network policy, and the pid, memory and CPU
  limits still apply.
- **How to undo it:** install Docker from Docker's own apt repository instead
  of snap, delete that line, and rerun `backend/scripts/gateway-network.sh
  remove` and `./dev.sh`.

Snap Docker has a second problem, which costs no security: it mounts its own
private `/tmp`, so sandboxes see an empty workspace under the default
`/tmp/agent-orch/trials`. That is why `backend/.env` here also sets
`WORKSPACE_ROOT` to an absolute path under the home directory
(`backend/.workspaces`, gitignored).

## Tests

```bash
cd backend
go test ./...
```

The build guide's specs live in `backend/spec/`; the rest of the tests sit
next to the code. Tests that need Postgres skip unless `TEST_DATABASE_URL`
points at a disposable database (see `backend/internal/db/dbtest`):

```bash
docker run -d --name orch-test-pg -e POSTGRES_PASSWORD=pg -p 5434:5432 postgres:16
export TEST_DATABASE_URL='postgres://postgres:pg@localhost:5434/postgres?sslmode=disable'
go test -race ./...
```
