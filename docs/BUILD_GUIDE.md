# Build guide

You build the core of the platform; this guide is the order, the definition
of done for each step, and the things worth learning on the way.
What the platform is for is in [GOALS.md](GOALS.md).

The order is core-first. Phase 1 builds the thinnest version of every piece
that the hello experiment touches, so a submitted experiment runs, gets
graded and shows up in the results matrix. Phases 2 and 3 then deepen each
piece (real models, scale, tenant hardening) on top of something that
already works.

## How to work through it

1. Pick the next step. Read its files' doc comments first: each stub states
   its contract and the edge cases that matter. A stub is a function whose
   body is `return ..., todo.Step(n)` (or `panic(todo.Step(n))` when it has
   no error to return); building it means replacing that line.
2. Run its specs, from `backend/`: `go test ./spec/ -v -run TestKey`, or the
   whole set with `go test ./spec/ -v`. A spec whose code is still a stub
   shows as `SKIP` with the step that builds it. Once the stub is gone, the
   spec runs for real: wrong code shows as a real failure.
3. When its specs `PASS`, the step is done; there's nothing to remove. A few
   specs check code that already exists in some form (the sandbox policy in
   step 3, the claim fairness in step 11), so they would fail rather than
   skip; those start with a `spectest.Pending(...)` line. Delete that line
   when you start the step.
4. Add your own tests for anything the specs don't cover. The specs are the
   minimum, not the whole job.
5. Open a PR per step (or per phase) and ask me for a review. I'll review for
   correctness, concurrency and security, and explain anything I flag.

Rule of thumb: get it correct first, measure second, optimize third.

## Target and decisions (2026-12-01)

- Scale target: 1000+ concurrent sandboxes across many hosts.
- Agents are black-box CLIs. The platform never parses agent internals; it
  observes model traffic (gateway), files (workspace), and logs (stdout).
- Multi-tenant from day one: every row has `tenant_id`, sandboxes never hold
  real provider keys.
- No DAG for now. One trial = one sandbox run of one task. Multi-step
  pipelines can come back later as a trial-internal concern.

## Map

| Phase | Step | Builds | Specs |
|---|---|---|---|
| 1. End to end | 0 | Local setup, test-agent image | none |
| | 1 | API keys, auth, `orch admin bootstrap` | m1: keys, 401s, roles |
| | 2 | Expansion, submission, experiment routes, `orch run` / `status` | m2, m1 isolation |
| | 3 | Harness env, failure classification, sandbox policy | m3 |
| | 4 | Command grader | m6 |
| | 5 | Simple claim/complete, `run_trial`, runner loop, simple sink | m4: claim, overlap, order, zombie |
| | 6 | Trial and grade routes, results matrix | none (manual) |
| 2. Real models | 7 | Pricing and the gateway (non-streaming) | m5 |
| | 8 | `gateway-only` network | none (manual) |
| | 9 | Batched sink, events SSE, `orch logs`, LLM-call route | your own |
| | 10 | Streaming through the gateway | your own |
| 3. Scale and tenancy | 11 | Full leases: renew, reaper, tenant cap, fairness, cancel | rest of m4 |
| | 12 | Runner operations: heartbeat, orphans, drain, fleet | your own |
| | 13 | Secrets, real quotas, row-level security | rest of m1 |
| | 14 | gVisor | none (manual, Linux) |
| | 15 | The measurements | none |

---

## Phase 1: the hello experiment, end to end

**Goal.** This works, and the Experiments page shows it:

```bash
cd backend
go run ./cmd/orch admin bootstrap acme you@example.com
export ORCH_API_KEY=ak_...            # printed once by bootstrap
go run ./cmd/orch run examples/hello/experiment.yaml --follow
```

8 trials run in Docker with no model and no network. In the matrix, `greet`
passes in every cell and `greet-fail` fails in every cell. Both tasks' trials
end `succeeded` (the agent exited 0); the *grade* is what differs. Keeping
those two apart is the point of the platform.

Deliberately left out of Phase 1: the gateway (hello uses fake models), lease
renewal and reaping, fairness, secrets, budgets, RLS. Each has a step later.

### Step 0: setup

1. `./dev.sh` from the repo root (Postgres, migrations, API, gateway,
   frontend; the runner exits until step 5).
2. Build the fake agent under the tag the hello experiment uses. Your
   `backend/.env` sets `DOCKER_DEFAULT_PLATFORM=linux/amd64` and the sandbox
   passes that through as `--platform`, so build for amd64 too, or Docker
   will try to pull it from the registry:

   ```bash
   docker build --platform linux/amd64 \
     -t ghcr.io/aadarshkt/agent-orch-test-cli:latest backend/docker/test-agent
   ```

3. Check it runs on its own. Its script uses `set -u`, so it needs every
   contract path variable, exactly what `harness_env` will give it in step 3:

   ```bash
   docker run --rm --platform linux/amd64 \
     -e AGENT_WORKSPACE=/workspace -e AGENT_REPO_DIR=/workspace/repo \
     -e AGENT_PROMPT_FILE=/workspace/task/prompt.md \
     -e AGENT_TASK_FILE=/workspace/task/task.json \
     -e AGENT_OUT_DIR=/workspace/out -e AGENT_MODEL=fake-small \
     ghcr.io/aadarshkt/agent-orch-test-cli:latest
   ```

   It should print `wrote /workspace/out/answer.txt` and exit 0.

### Step 1: keys and auth

**Files:** `internal/tenancy/apikeys.go`, `internal/tenancy/auth.go`,
`orch admin bootstrap` in `cmd/orch/main.go`.

1. `GenerateKey`, `ParseKey`, `VerifyKey`. The hash is
   HMAC-SHA256(pepper, secret), pepper from `API_KEY_PEPPER` (add one to
   `backend/.env`; refuse to start without it rather than default it).
2. `Authenticate`: read `Authorization: Bearer ak_...`, look up the
   `ApiKey` row by prefix, verify, check `revoked_at`, build a `Principal`
   (role comes from the key row). One 401 body for every failure.
3. `Authorize`: `ErrForbidden` (403) unless `p.Can(role)`.
4. `orch admin bootstrap <slug> <email>`: in one transaction create the
   `Tenant`, the `User`, an `owner` `Membership` and an `ApiKey`; print the
   plaintext key once.

**Specs:** m1 `TestKeyFormatAndParse`, `TestHashVerifiesOnlyTheRightSecret`,
`TestGatewayKind`, `TestMalformedKeysAreRejected`. The route specs
(`TestRequestsWithoutAValidKeyAre401`, `TestTenantsNeverSeeEachOther`,
`TestViewersCannotSubmit`) need step 2's routes and a test database
(`TEST_DATABASE_URL`, see `internal/db/dbtest`); finish them there.

**Done when:** bootstrap prints a key, and `curl -H "Authorization: Bearer <key>"
localhost:8010/experiments` gets past auth (to the 501), while a wrong key gets 401.

**Learn:**
- Why API keys use a fast keyed hash (HMAC) and passwords a slow one
  (argon2). The difference is entropy; be able to explain it.
- Constant-time comparison (`hmac.Equal`, `crypto/subtle`) and why `==` leaks.

### Step 2: experiments in, trials out

**Files:** `internal/experiments/expand.go`, `internal/experiments/service.go`,
`internal/tenancy/quotas.go` (minimal), routes in `internal/api/experiments.go`,
`orch run` / `orch status` in the CLI.

Read `internal/config/schema.go` and `loader.go` first; expansion builds on them.

1. `Expand` and `Fingerprint`, following their doc comments.
2. `CheckCanSubmit`, minimal: only the queued-trials cap. The monthly
   budget comes in step 13.
3. `experiments.Submit` in one transaction (`pgx.BeginFunc`): upsert inline
   runtimes, get or create the `task_sets` row (version = content hash of the
   tasks) and its `tasks` rows, `Expand`, `CheckCanSubmit`, bulk-insert the
   trials as `queued` with `plan` (the `TrialPlan` as JSON) and the
   fingerprint.
4. Routes: `POST /experiments` (rebuild the spec and tasks from the request
   with `config.ParseExperiment` and `config.ParseTask`; a `config.Error` is
   a 422 with its message),
   `GET /experiments` (one grouped query for the status counts), `GET
   /experiments/{id}` (404 for another tenant's id; leave `matrix` empty
   until step 6).
5. CLI: `run` loads locally (reuse `load`), POSTs, prints the id; `--follow`
   polls `GET /experiments/{id}` and prints counts until no trial is queued
   or running. `status` prints the counts once. Send `ORCH_API_KEY` as the
   bearer token.

**Specs:** all of m2; m1's three route specs.

**Done when:** `orch run examples/hello/experiment.yaml` creates 8 queued
trials, and after pasting your key into Settings, the Experiments page lists
it with `queued: 8`.

**Learn:**
- Deterministic hashing (canonical JSON), and why Go's map iteration order
  (randomized on purpose) means you can't hash a map by walking it.
- Bulk inserts: time 100k trials row by row vs one multi-row `INSERT` vs
  `tx.CopyFrom` (Postgres `COPY`); keep the numbers.
- Doing all of submission in one transaction, so a failure leaves nothing
  half-queued.
- Why "not found" beats "forbidden" for other tenants' resources.

### Step 3: the trial contract

**Files:** `HarnessEnv` in `internal/runner/contract.go`, `Classify` in
`internal/runner/outcome.go`, `RunArgs` / `Create` in
`internal/sandbox/docker.go`.

1. `HarnessEnv`, following the precedence in its doc comment.
2. `Classify`, following the rules in its doc comment.
3. Sandbox policy, which the provider stores today but doesn't apply:
   `Network: ""` becomes `--network none`, a name becomes `--network <name>`;
   `OCIRuntime` becomes `--runtime <name>`; each label becomes
   `--label k=v`; `Create` refuses an env file inside the workspace (a
   `*sandbox.Error`). These four specs start with a `spectest.Pending` line:
   delete those lines first.

**Specs:** all of m3.

**Learn:** why the env file must live outside the workspace (the agent can
read, and upload, everything inside it), and why misclassifying an image-pull
failure as "the model failed" corrupts every benchmark.

### Step 4: the command grader

**Files:** `internal/graders/command.go`.

Run the check inside the trial's sandbox with `gc.Sandbox.Run(...)` and the
grader's timeout. Follow the doc comment: tail-only output, `Passed: nil`
for "nothing to run", `timed_out` flag.

**Specs:** all of m6.

### Step 5: the runner, simplest version

**Files:** `internal/runner/lease.go` (`Claim`, `Complete`),
`internal/runner/runner.go` (`RunTrial`, `Run`),
`internal/telemetry/sink.go` (`PostgresBatchSink`, simple version).

1. **`Claim`** without fairness or tenant caps: one statement,
   `UPDATE trials SET status='leased', lease_owner=..., lease_expires_at=...,
   attempts=attempts+1 WHERE id IN (SELECT id FROM trials WHERE
   status='queued' ORDER BY priority DESC, queued_at LIMIT $2 FOR UPDATE
   SKIP LOCKED) RETURNING *`, scanned with
   `pgx.CollectRows(rows, pgx.RowToStructByName[db.Trial])`.
2. **`Complete`** with fencing from the start: update only `WHERE id = ...
   AND lease_owner = $1 AND status IN ('leased', 'running')`, and return
   whether a row changed (`tag.RowsAffected()`). It's one extra condition,
   and skipping it is the bug that's hardest to find later.
3. **`PostgresBatchSink`**, simple: `Emit` appends to a slice (under a
   mutex: every trial goroutine emits into it), `Flush` inserts the slice in
   one statement. The size/time triggers and backpressure come in
   step 9.
4. **`RunTrial(ctx, trial)`**, in this order, with everything after the key
   cleaned up by `defer`:
   1. Load the `tasks` row and rebuild the `TaskSpec` (`json.Unmarshal` of
      `task.Spec` into a `config.TaskSpec`); the plan is `trial.Plan`
      (unmarshal it into an `experiments.TrialPlan`).
   2. Set `status='running'`, `started_at`.
   3. Issue a gateway key (`GenerateKey("gk")`, store a `gateway_keys` row
      tied to the trial). Hello never uses it, but the env needs one.
   4. Stage the workspace under `WorkspaceRoot/<trial_id>/workspace`:
      `task/prompt.md`, `task/task.json`, `out/`, and the repo via
      `gitfetch.ResolveSource` when the task has one.
   5. Write the env file (`HarnessEnv(...)`) to
      `WorkspaceRoot/<trial_id>/env`, next to the workspace, not inside it.
   6. `Provider.Create(...)` with the runtime's image, the experiment's
      network setting (`none` means `Network: ""`), labels
      `orch.trial=<id>`, `orch.runner=<runner_id>`.
   7. `sb.Run(ctx, command, timeout, onOutput)`, where `onOutput` emits a
      `log` event per line. A timeout is an error wrapping
      `sandbox.ErrTimeout` (`errors.Is`).
   8. Grade with each grader from the experiment spec; insert `grades` rows;
      set the trial's `score`.
   9. `Classify(...)`, then `Complete(...)`.
   10. Deferred: revoke the gateway key, `sb.Destroy(ctx)`, `Sink.Flush(ctx)`.
       Use a fresh context for these (`context.WithoutCancel(ctx)`), so a
       cancelled trial still cleans up.

   Artifacts from `out/` can wait: once the rest works, upload
   `sb.Collect([]string{"out/**"})` through `internal/storage` (key it by
   trial id) and insert `artifacts` rows.
5. **`Run(ctx)`**, simple: loop `Claim(capacity - len(running))`, start a
   goroutine per trial (with its own cancellable context, kept in
   `r.running`), drop finished ones, sleep `PollInterval`. No renewal yet
   (keep trials well under the 60s lease, which hello is), no reaping, no
   drain.

**Specs:** m4 `TestClaimSetsLeaseFields`, `TestConcurrentClaimsNeverOverlap`,
`TestPriorityThenAge`, `TestLateCompletionFromAZombieIsDropped`. They need a
throwaway Postgres; the file's header has the one-line `docker run`.

**Done when:** with the runner running (`go run ./cmd/runner` from
`backend/`, or restart `dev.sh`), the 8 queued trials from
step 2 go `queued -> leased -> running -> succeeded`, and `grades` has 8
rows: 4 passed (`greet`), 4 failed (`greet-fail`).

**Learn:** `SELECT ... FOR UPDATE SKIP LOCKED`: what it locks, and why it
beats a queue polled with plain `SELECT`. Fencing: why `Complete` checks the
lease owner. Goroutines and `context.Context`: how cancelling a context
stops a trial, and what `go test -race` catches in the runner's shared map.

### Step 6: results on screen

**Files:** `internal/api/trials.go` (`getTrial`, `listGrades`), the
matrix in `GET /experiments/{id}`, `orch status` showing pass rates.

1. `GET /trials/{id}` and `GET /trials/{id}/grades`, tenant-scoped (404
   otherwise).
2. The matrix: one `MatrixCell` per (task, agent, model), aggregated over
   seeds. Count `passed` from grades and `infra_failed` from
   `failure_kind='infra'`. Do it in one grouped query, not a loop.
3. Mark the experiment `succeeded` (and set `finished_at`) when its last
   trial finishes: in `Complete`, or lazily when it's read.

**Done when:** the Phase 1 goal at the top of this section works, and the
results matrix shows `greet` green and `greet-fail` red. Click into a trial
and see its status and grades.

This is the end-to-end platform. Everything after this deepens a piece of it.

---

## Phase 2: real models through the gateway

### Step 7: pricing and the gateway

**Files:** `internal/gateway/pricing.go`, `internal/gateway/gateway.go`, and
the wiring in `cmd/gateway/main.go`.

Non-streaming first. The gateway resolves the `gk_` key to its trial (401
and never forwarded if unknown or revoked), refuses with 402 once the trial's
budget is spent, swaps in the real provider key, forwards, reads usage from
the response, and emits a `telemetry.LLMCall` with a per-trial `Seq`.

**Specs:** all of m5.

**Learn:** reverse proxying in Go (`http.Client` with a custom request, or
`httputil.ReverseProxy` and its `Rewrite` hook), and testing it with a fake
`http.RoundTripper` the way the m5 specs do; why per-trial keys mean a
leaked sandbox key dies with the trial.

**Measure:** added latency per proxied call (p50/p99). Target: under 10ms
p99 of overhead.

### Step 8: the `gateway-only` network

Create a Docker network with `docker network create --internal`, attach the
gateway to it, and run `gateway-only` sandboxes on it, so the only host they
can reach is the gateway. Set `GATEWAY_URL` to the gateway's address on that
network.

**Done when:** from inside a `gateway-only` sandbox, the gateway answers and
`curl https://example.com` fails.

### Step 9: the trace

**Files:** `PostgresBatchSink` (properly), `listLLMCalls` and
`streamEvents` in `internal/api/trials.go`, `orch logs`.

1. Batch sink: flush at N records or T milliseconds, whichever is first.
   Bound the buffer; when it's full, drop log lines before status events.
2. `GET /trials/{id}/llm-calls` in `seq` order: the trajectory as the model
   saw it.
3. `GET /trials/{id}/events` as SSE: replay after `Last-Event-ID`, then tail.
   The old Python events route at commit 83eaec1 has a working
   replay-then-tail loop to adapt; in Go, flush each event with
   `http.Flusher` and stop when `r.Context()` is done.
4. `orch logs <trial>` streams that endpoint.

**Done when:** point the openrouter harness (`backend/docker/openrouter-agent`)
at the gateway, run one trial with a cheap model, and watch its log lines and
model calls appear live on the Trial page.

**Learn:** backpressure: what the sink does when the DB is slower than the
agents. A buffered channel with a `select` and a `default` case is the Go
idiom for "enqueue, or drop if full".

### Step 10: streaming

SSE passthrough in the gateway: forward chunks as they arrive, read usage
from the final chunk, record the call when the stream ends (including when
the client disconnects mid-stream).

---

## Phase 3: scale and multi-tenancy

### Step 11: full leases

**Files:** `internal/runner/lease.go`, `experiments.Cancel` and its route.

1. `Renew`: extend held leases; return the ids that were lost or
   `cancel_requested`, and have the runner stop those sandboxes (cancel their
   contexts).
2. `ReapExpired`: requeue expired leases; fail as `infra` once out of
   attempts. Safe from every runner at once.
3. Tenant cap and fairness in `Claim` (delete the `spectest.Pending` lines in
   `TestTenantConcurrencyCap` and `TestFairAcrossTenants` first): rank each
   tenant's queued trials
   with `row_number() over (partition by tenant_id order by priority desc,
   queued_at)`, order by that rank, and skip tenants at
   `max_concurrent_trials`.
4. `experiments.Cancel` and `POST /experiments/{id}/cancel`.

**Specs:** the rest of m4.

**Learn:** leases vs locks (a lease expires, so a dead runner can't hold
work forever); fair scheduling with window functions.

### Step 12: runner operations

**Files:** `Runner.Run` (fully), `ReapOrphans`, `internal/api/fleet.go`.

Heartbeat into the `runners` table; on startup remove containers labelled
with this runner's id that no held lease accounts for; on SIGTERM stop
claiming and drain, up to a timeout (`cmd/runner` already turns SIGTERM into
a cancelled context). Then the fleet route for the Fleet page.

**Done when:** `kill -9` a runner mid-trial; its trials are requeued after
the lease expires and finish on another runner, and its leftover containers
are removed when it restarts.

### Step 13: tenant hardening

**Files:** `internal/tenancy/secrets.go`, `internal/tenancy/quotas.go`
(fully), a new migration for RLS (`internal/db/migrations/00002_*.sql`).

1. `SecretBox` with AES-256-GCM, a fresh nonce per encryption, the tenant id
   as associated data, and a version byte up front. Then store each tenant's
   provider keys with it, and have the gateway decrypt the trial's tenant's
   key instead of reading one from the environment.
2. Quotas: the monthly budget (spent this month plus the estimate).
3. Row-level security as a second wall: enable RLS on tenant tables with a
   policy on `current_setting('app.tenant_id')`, set per transaction from the
   Principal. Write one test proving a query that forgets `WHERE tenant_id`
   still can't see another tenant's rows.

**Specs:** m1's three secret specs.

**Learn:** authenticated encryption: what the nonce is for, and what
associated data buys you (binding a secret to its tenant).

### Step 14: gVisor

On a Linux host, install `runsc`, register it with Docker, and run the hello
experiment with `sandbox.oci_runtime: runsc`. Understand what it adds over
namespaces and cap-drop: a user-space kernel between the agent and the host's
syscalls, which is why it's required when tenants share a host.

### Step 15: the measurements

Each of these decides a later optimization; collect them once the pieces
exist, and keep the numbers in the PR descriptions.

- **Auth:** requests/second for an authenticated `GET /experiments` with 1
  vs 10k API keys in the table. It should not change; if it does, find out
  why.
- **Trial startup:** time from "leased" to "agent process started", split
  into image pull, repo checkout and container start. This decides the next
  big optimization (warm pools, snapshotting).
- **Leases:** 4 runner processes x 50 capacity against the hello experiment
  scaled to 5,000 trials. Claims per second, p99 claim latency, Postgres CPU.
  Find the first bottleneck before guessing at it.
- **Gateway:** overhead per call (step 7).

---

## After the core

These come once phases 1-3 run end to end. The interfaces were shaped with
them in mind.
- **Failure taxonomy:** an LLM classifier over trajectories (gateway records
  + logs) labelling why each failed trial failed, rolled up per model.
- **LLM-judge grader** next to the command grader.
- **`orch compare`:** two experiments side by side, matched on fingerprint.
- **Warm sandboxes:** prebuilt task images and a pool of started containers.
- **Second sandbox provider:** Kubernetes Jobs or Firecracker behind
  `sandbox.Provider`.
- **ClickHouse** behind `telemetry.Sink`, once measurements show Postgres is the
  limit.
- **Security swarm mode:** built (2026-12-10), see `internal/swarm` and the
  README. Findings and finding groups are rows; dedup is deterministic
  (file + CWE family + nearby lines); each group gets a verification trial
  whose PoC is replayed without a model at the vulnerable and fixed commits.
  Harnesses: Claude Code, opencode and Command Code (the last two for free
  models). The gateway proxies OpenCode Zen (`/opencode/inference/...`,
  chat completions and the Responses API, key "public" for free models when
  the tenant has none) and Command Code's own CLI protocol
  (`POST /commandcode/v1/generate`, NDJSON, plus relayed account GETs; the
  CLI is pointed there with `COMMANDCODE_SANDBOX=true` +
  `COMMANDCODE_API_URL`, which is undocumented, so the image pins the CLI
  version). Next: real benchmark targets (2-3 known, fixed Python CVEs),
  then LLM-assisted dedup once runs show what the simple one misses.
- **Deploy split:** the API no longer runs containers, so the compose file's
  Docker socket mount moves from the API service to dedicated runner hosts.

## Things already in place

Steps 1-15 are built (2026-12-03): every spec in `backend/spec/` passes, the
hello experiment runs end to end, and `backend/bench/README.md` has the
first measurements. Notes on where the build went its own way:

- Trials are bulk-inserted with `INSERT ... SELECT FROM unnest(...)`, not
  `COPY`: Postgres refuses `COPY FROM` into a table under row-level
  security, which the API runs with.
- RLS is applied per connection: the API's pool switches a connection to
  the `orch_tenant` role and sets `app.tenant_id` when it is acquired for a
  Principal, and resets it on release (`internal/tenancy/rls.go`). The
  table owner (auth's key lookup, runner, gateway) bypasses the policies.
- `Claim` locks the tenants with queued work before ranking, which makes
  the concurrency cap exact under concurrent claims at the cost of claims
  for one tenant taking turns; the lease benchmark is where to watch that.
- Prices are an embedded `internal/gateway/pricing.yaml` (overridable with
  `PRICING_FILE`) rather than a file under `backend/config/`, so the
  binary can't ship without them.
- Provider keys come from tenant secrets; `GATEWAY_ENV_PROVIDER_KEYS=1`
  lets a single-tenant laptop use the gateway's own environment instead.

Already in place before the build:

- The backend is Go (moved from Python on 2026-12-03, before any milestone
  was built): four binaries in `backend/cmd/`, packages in `backend/internal/`.
- Experiment schema and loader with strict validation (`internal/config/`)
  and `orch validate`.
- Database schema for everything above, as one SQL migration
  (`internal/db/migrations/`, applied by `orch admin migrate`), with a Go
  struct per table in `internal/db/models.go`.
- Hardened Docker sandbox: cap-drop, no-new-privileges, pids, memory and CPU
  limits, socket-mount refusal, symlink-safe workspace I/O.
- Git source fetching with a cache and tokens kept out of argv and `.git`.
- Artifact store (local disk or S3).
- Harness images updated to the contract: `test-agent` (no model; use it
  first), `openrouter-agent`, `aider-agent`.
- Frontend pages for experiments, the results matrix, trials, fleet and
  settings. They show "not built yet" for each 501 until the backend lands.
