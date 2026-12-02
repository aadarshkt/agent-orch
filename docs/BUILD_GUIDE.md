# Build guide

You build the core of the platform; this guide is the order, the definition
of done for each piece, and the things worth learning on the way. Every
milestone ends with something that works end to end, so you are never more
than one milestone away from a demo.

## How to work through it

1. Pick the next milestone. Read its files' docstrings first: each stub states
   its contract and the edge cases that matter.
2. Run its specs: `venv/bin/python -m pytest tests/spec/test_m1_tenancy.py`.
   They show as `xfail` until the code exists. Once you start, wrong code
   shows as real failures.
3. When they pass, pytest fails with `XPASS(strict)`. Delete the `xfail`
   marker in that file. That's your "done" signal.
4. Add your own tests for anything the specs don't cover. The specs are the
   minimum, not the whole job.
5. Open a PR per milestone and ask me for a review. I'll review for
   correctness, concurrency and security, and explain anything I flag.

Rule of thumb: get it correct first, measure second, optimize third. Each
milestone has a "measure" item for that reason.

## Target and decisions (2026-12-01)

- Scale target: 1000+ concurrent sandboxes across many hosts.
- Agents are black-box CLIs. The platform never parses agent internals; it
  observes model traffic (gateway), files (workspace), and logs (stdout).
- Multi-tenant from day one: every row has `tenant_id`, sandboxes never hold
  real provider keys.
- No DAG for now. One trial = one sandbox run of one task. Multi-step
  pipelines can come back later as a trial-internal concern.

---

## Milestone 1: tenancy

**Files:** `src/tenancy/api_keys.py`, `secrets.py`, `auth.py`, `quotas.py`,
and `orch admin bootstrap` in `src/cli/main.py`.
**Specs:** `tests/spec/test_m1_tenancy.py` (the isolation tests need
milestone 2's list/get routes too; finish them there).

What to learn:
- Why API keys use a fast keyed hash (HMAC) and passwords use a slow one
  (argon2). The difference is entropy; be able to explain it.
- Constant-time comparison (`hmac.compare_digest`) and why `==` leaks.
- Authenticated encryption (AES-GCM): what the nonce is for, what
  "associated data" buys you (binding a secret to its tenant).
- Why "not found" beats "forbidden" for other tenants' resources.

Then add Postgres row-level security as a second wall: a migration that
enables RLS on tenant tables, with a policy on
`current_setting('app.tenant_id')`, set per transaction from the Principal.
Write one test proving that a query that forgets its `WHERE tenant_id` still
can't see another tenant's rows.

**Measure:** requests/second for an authenticated `GET /experiments` with
1 vs 10k API keys in the table. It should not change. If it does, find out
why.

## Milestone 2: experiments in, trials out

**Files:** `src/experiments/expand.py`, `src/experiments/service.py`, routes in
`src/api/routes/experiments.py`, and `orch run` / `orch status` in the CLI.
**Specs:** `tests/spec/test_m2_expand.py`, plus the rest of the m1 isolation
specs.

The config format (`src/config/schema.py`) and loader are already done; read
them first, since expansion builds directly on them.

What to learn:
- Deterministic hashing (canonical JSON) and why `hash()` is unusable across
  processes.
- Bulk inserts. Time inserting 100k trials row by row vs one bulk
  `insert()`; keep the numbers.
- Doing all of submission in one transaction, so a failure leaves nothing
  half-queued.

Done when: `orch run examples/hello/experiment.yaml` creates 8 queued trials
and the Experiments page lists it.

## Milestone 3: one trial, safely

**Files:** `harness_env` in `src/runner/contract.py`, `src/runner/outcome.py`,
`Runner.run_trial` in `src/runner/runner.py`, and network/runtime/labels in
`src/sandbox/docker_sandbox.py`.
**Specs:** `tests/spec/test_m3_trial.py`.

A trial's life: issue a gateway key, stage the workspace (repo via
`src/tools/git_fetcher.py`, `task/prompt.md`, `task/task.json`), write the
env file *outside* the workspace, run the sandbox, stream output, collect
`out/`, classify, record, revoke the key, destroy the sandbox. Everything
after "issue key" must run whatever fails (try/finally).

Security items, in order of importance:
1. The env file lives outside the workspace. The old code put it inside,
   where the agent could read and even upload it as an artifact.
2. `--network none` by default; `gateway-only` means a Docker network whose
   only reachable host is the gateway. Look at `docker network create
   --internal` and how a container on an internal network reaches one
   service.
3. gVisor: install `runsc` on a Linux host and run the hello trial under it.
   Understand what it adds over namespaces + cap-drop: a user-space kernel
   between the agent and the host's syscalls. That's why it's required when
   tenants share a host.

**Measure:** time from "leased" to "agent process started", split into
image pull, repo checkout, and container start. This number decides the
next big optimization (warm pools, snapshotting).

## Milestone 4: many trials, many hosts

**Files:** `src/runner/lease.py`, `Runner.run_forever` and `reap_orphans`,
`src/api/routes/fleet.py`.
**Specs:** `tests/spec/test_m4_lease.py` (needs `TEST_DATABASE_URL`; the file
header shows a one-line Docker command).

This is the distributed-systems milestone. What to learn:
- `SELECT ... FOR UPDATE SKIP LOCKED`: what it locks, and why it beats a
  queue table polled with plain `SELECT`.
- Leases vs locks: a lease expires on its own, so a dead runner can't hold
  work forever.
- Fencing: why `complete()` must check the lease owner (zombie runners).
- Fair scheduling: a window function (`row_number() over (partition by
  tenant_id ...)`) to interleave tenants.
- Graceful drain on SIGTERM.

**Measure:** run 4 runner processes x 50 capacity against the hello
experiment scaled to 5,000 trials. Report claims per second, p99 claim
latency, and Postgres CPU. Find the first bottleneck before guessing at it.

## Milestone 5: the gateway and the trace

**Files:** `src/gateway/app.py`, `src/gateway/pricing.py`,
`PostgresBatchSink` in `src/telemetry/sink.py`, the trial events SSE route,
`orch logs`.
**Specs:** `tests/spec/test_m5_gateway.py`. Write your own for the batch sink.

What to learn:
- Reverse proxying with `httpx` and streaming bodies (SSE passthrough while
  reading usage from the final chunk).
- Backpressure: what the sink does when the DB is slower than the agents.
- Point the openrouter harness (`backend/docker/openrouter-agent`) at the
  gateway and watch a real trajectory show up on the Trial page.

Do non-streaming first, get the specs green, then streaming.

**Measure:** added latency per proxied call (p50/p99). Target: under 10ms
p99 of overhead.

## Milestone 6: grading and comparison

**Files:** `src/graders/command.py`, the results matrix in
`GET /experiments/{id}`, `orch compare`.
**Specs:** `tests/spec/test_m6_grader.py`.

Done when: the hello experiment shows `greet` passing and `greet-fail`
failing in the matrix, and `orch compare` lines up two runs by fingerprint.

## After the core

These come once milestones 1-6 run end to end. The interfaces were shaped
with them in mind.
- **Failure taxonomy:** an LLM classifier over trajectories (gateway records
  + logs) labelling why each failed trial failed, rolled up per model.
- **LLM-judge grader** next to the command grader.
- **Warm sandboxes:** prebuilt task images and a pool of started containers.
- **Second sandbox provider:** Kubernetes Jobs or Firecracker behind
  `BaseSandboxProvider`.
- **ClickHouse** behind `TraceSink`, once measurements show Postgres is the
  limit.
- **Security swarm mode:** findings as first-class records, dedupe across
  agents, a verification trial that reproduces each finding's PoC.
- **Deploy split:** the API no longer runs containers, so the compose file's
  Docker socket mount moves from the API service to dedicated runner hosts.

## Things already in place

- Experiment schema and loader with strict validation (`src/config/`) and
  `orch validate`.
- Database schema for everything above, with one fresh Alembic migration.
- Hardened Docker sandbox: cap-drop, no-new-privileges, pids, memory and CPU
  limits, socket-mount refusal, symlink-safe workspace I/O.
- Git source fetching with a cache and tokens kept out of argv and `.git`.
- Artifact store (local disk or S3).
- Harness images updated to the contract: `test-agent` (no model; use it
  first), `openrouter-agent`, `aider-agent`.
- Frontend pages for experiments, the results matrix, trials, fleet and
  settings. They show "not built yet" for each 501 until the backend lands.
