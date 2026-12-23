# Start here on a new machine

How to get agent-orch running from a fresh clone, and where the work stands
(2026-12-21, branch `go-migration`). What the project is for:
[GOALS.md](GOALS.md). How it is built: the [README](../README.md).

## What you need

| | Minimum | Notes |
|---|---|---|
| CPU / memory | 4 cores, 8 GB | Suggested. Developed on 8 cores and 16 GB. A Command Code agent used about 150 MB while auditing the toy repo, but may use up to 2 CPUs and 4 GB |
| Disk | 15 GB free | Suggested. Agent images are 0.2 to 1.8 GB each, plus build images and `node_modules` (0.6 GB) |
| Docker | Docker Engine from Docker's apt repository, or Docker Desktop | **Avoid the snap package**, see below |
| Node.js | 20.9 or newer | For the web UI |
| Go | 1.26 or newer, optional | Without it `dev.sh` builds in a container |
| Other | `git`, `bash`, `curl`, `openssl`, `lsof` | |

The runner takes up to 20 sandboxes at once. On a small machine set
`RUNNER_CAPACITY=4` in `backend/.env`.

**Network:** the machine must reach the model provider. Some corporate proxies
(Zscaler, for one) block opencode.ai and openrouter.ai.

## Keys

| Key | Where it comes from | Where it lives |
|---|---|---|
| `API_KEY_PEPPER`, `SECRETS_MASTER_KEY` | `dev.sh` generates them | `backend/.env` (never committed) |
| `ORCH_API_KEY` (`ak_...`) | `orch admin bootstrap`, printed once | Your shell, and the web UI's Settings page |
| `COMMAND_CODE_API_KEY` | commandcode.ai | Tenant secret, encrypted in Postgres |
| `ANTHROPIC_API_KEY` (optional) | console.anthropic.com, billed per use | Tenant secret |

Command Code's `:free` models cost nothing per request, but the account must
hold at least $1 of credits; the $1/month Go plan is enough. The provider may
keep and train on prompts sent to free models, so **never use them on code
where you might find an unreported vulnerability**.

The database doesn't move with the repo: a new machine starts empty, so
bootstrap a tenant and store the provider key again.

## Start it

```bash
git clone https://github.com/aadarshkt/agent-orch.git && cd agent-orch
git checkout go-migration
./dev.sh          # leave it running; Ctrl+C stops everything but Postgres
```

`dev.sh` is the only startup script. It starts Postgres in Docker (5433),
builds the backend, creates `backend/.env`, applies migrations, creates the
sandbox network and its relay (`backend/scripts/gateway-network.sh`), and runs
the API (8010), gateway (8020), runner and web UI (3001). It **force-kills
whatever already uses ports 8010, 8020 and 3001**.

In a second terminal, create a tenant and run the whole pipeline with the fake
agent (no model, no key, a few seconds):

```bash
cd backend
./bin/orch admin bootstrap dev you@example.com     # prints the API key once
export ORCH_API_KEY=ak_...
./examples/swarm/toy/make-repo.sh
docker build -t agent-orch-swarm-fake:latest docker/swarm-fake-agent
./bin/orch swarm run examples/swarm/toy/swarm.yaml --follow
```

Expect 3 distinct findings, 1 confirmed, `known vulnerability: FOUND`. Then a
real model:

```bash
echo "Paste the Command Code key, then Enter:"; read -rs CC_KEY
printf '%s' "$CC_KEY" | ./bin/orch admin set-secret dev COMMAND_CODE_API_KEY; unset CC_KEY
docker build -t agent-orch-commandcode:latest docker/commandcode-agent
./bin/orch swarm run examples/swarm/toy/swarm-commandcode.yaml --follow
```

The default model is DeepSeek V4.1 Flash (`deepseek/deepseek-v4.1-flash`),
paid but cheap: about $0.30 for a 12-agent benchmark run off-peak, double in
its peak hours (Mon-Fri 01-04 and 06-10 UTC). With `OFF_PEAK_ONLY=true` in
`backend/.env` the runner starts no trials then; the swarm report's `calls`
line shows how many calls were billed at peak. Free models still work (Beam,
`beam-contributor:free`, was the best in a small test on 2026-12-21) but allow
only 1,000 requests a day, about one benchmark run. On Apple Silicon, add
`--platform linux/amd64` to each `docker build`.

### If you are stuck with snap Docker

Before running `dev.sh`:

```bash
cp backend/.env.example backend/.env
echo "SANDBOX_NO_NEW_PRIVILEGES=false" >> backend/.env
echo "WORKSPACE_ROOT=$PWD/backend/.workspaces" >> backend/.env
```

The first line weakens the sandbox; the README's "Known security gaps" says how.

### When something goes wrong

- **`failed`, or a `WARNING` in the report:** some or all agents crashed or ran
  out of time, so "0 findings" there doesn't mean the code is clean.
- **Why a trial failed:** `./bin/orch logs <trial-id>`, or its page in the UI.
- **The relay:** `backend/scripts/gateway-network.sh check` must reach the
  gateway and fail to reach the internet.

## Where the work stands

- The pipeline works end to end with the fake agent.
- It also works end to end with a real model (Command Code, Beam, 2026-12-21):
  the planted path traversal is found, confirmed and gone at the fix, with no
  false positives.
- A first real benchmark, `backend/benchmarks/mail-parser` (a 2026 CVE), is
  found by Beam in 2 of 2 runs and by DeepSeek V4.1 Flash in 1 of 1, for
  $0.24. See its `RESULTS.md`.
- Every run can be compared in Grafana: `./evals/grafana/up.sh`, then
  http://localhost:3002 (see `evals/README.md`).
- No unknown bug in a real project has been looked for yet.

Known problems:

- `TestRefusesSocketAndItsParents` fails on Linux: `CheckMountSource` allows
  `/var`. It doesn't expose the Docker socket, but should be refused.
- "Confirmed" means the agent's own PoC exited 0. Without a `fixed_commit`
  nothing independent checks it, so a person must review every finding.
- The toy repo's README says it is deliberately vulnerable, so it tests the
  pipeline, not a model's skill.

## Next: benchmark on known vulnerabilities

Nothing here is built yet. Score a model only on bugs made public **after** its
training cutoff, or it may be remembering the answer. The public date is the
earliest of the advisory, the fix commit and any public issue.

For each target: pin the vulnerable commit and the fix, build an image with its
dependencies, prove it with a reference PoC (passes at the vulnerable commit,
fails at the fix, 5 times out of 5), remove hints, then freeze it. Keep some
targets held out from prompt tuning.

Candidates, not vetted yet; start with mail-parser:

| Library | Advisory | Bug |
|---|---|---|
| mail-parser | GHSA-fr3h-cpq2-9496 | Path traversal in attachment extraction |
| termux-sync | GHSA-x9x8-xcv7-5x5g | Archive restore writes outside its folder |
| python-semver | GHSA-3qgw-g8j9-rcg4 | ReDoS |
| soapbar | GHSA-859w-52fx-hcm6 | Accepts an unauthenticated certificate |
| pygeoapi | GHSA-6x95-wq6m-qwpf | SQL injection |

Older CVEs, for a separate control score because models may know them:

| Library | Advisory | Vulnerable commit | Fixed commit |
|---|---|---|---|
| jinja2 | GHSA-462w-v97r-4m45 | `78d2f672149e5b9b7d539c575d2c1bfc12db67a9` | `a2a6c930bcca591a25d2b316fcfd2d6793897b26` |
| tqdm | GHSA-g7vv-2v7x-gj9p | `cc372d09dcd5a5eabdc6ed4cf365bdb0be004d44` | `4e613f84ed2ae029559f539464df83fa91feb316` |
| py7zr | GHSA-m8xw-9x5x-6vh3 | `04e3af5ae5092137ee7b015b85efac1c7fd8974e` | `1bb43f17515c7f69673a1c88ab9cc72a7bbef406` |
| pyjwt | GHSA-ffqj-6fqr-9h24 | `24b29adfebcb4f057a3cef5aaf35653bc0c1c8cc` | `9c528670c455b8d948aff95ed50e22940d1ad3fc` |
| sqlparse | GHSA-rrm6-wvj7-cwh2 | `b949fdf9a1538f98b57612bef6306fc38f32aaf7` | `c457abd5f097dd13fb21543381e7cfafe7d31cfb` |
| pydash (spare) | GHSA-8mjr-6c96-39w8 | `1947d2ad210129d1c2925f0c8837323d7fd420db` | `6ff0831ad285fff937cafd2a853f20cc9ae92021` |

Report anything new privately, through the project's `SECURITY.md` or GitHub's
private vulnerability reporting.
