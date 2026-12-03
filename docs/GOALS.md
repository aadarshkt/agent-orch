# What we are building

agent-orch is a platform for running AI agents on tasks inside sandboxes, at
large scale, and understanding exactly what each agent did and why it
succeeded or failed.

## Priority order

The rest of this document describes the destination. This section is the
order we get there in. Each step starts only when the one before it is done,
and "done" means a result, not a list of features.

1. **Prove the swarm finds real vulnerabilities.** (Now.)
   Build one narrow path, end to end, on one host: a repository at a commit,
   10 to 20 agents, findings stored as records, simple deduplication, a
   verification run per finding that writes and runs a proof-of-concept test,
   and a report. Use only the platform pieces this path needs: experiments,
   trials, the runner, the sandbox, the gateway and traces.
   Test it on 2 or 3 open-source repositories with a known vulnerability that
   has since been fixed, checked out at the commit before the fix, so there is
   a right answer to check against.
   *Done when:* the swarm finds the known vulnerability; its proof-of-concept
   passes at the vulnerable commit and fails at the fixed one; and the report
   shows how many false positives there were and what each confirmed finding
   cost.

2. **Find new vulnerabilities, and report them responsibly.**
   Point the swarm at repositories with no known answer. Every confirmed
   finding is reported privately to the maintainers first (GitHub private
   vulnerability reporting, or the project's SECURITY.md), and published only
   after it is fixed or after about 90 days. Unconfirmed findings are never
   reported.
   *Done when:* maintainers accept findings. The number we track is confirmed
   findings that maintainers accept, and the cost of each, not how many agents
   ran.

3. **Scale and harden.** Only after steps 1 and 2 work, and shaped by what
   those runs measured: 1,000+ concurrent sandboxes across many runners, crash
   recovery, tenant hardening (row-level security, quotas), gVisor, and
   evaluation benchmarks for choosing agents and models.

4. **Run 24/7.** Watches, triggers on push and pull request, schedules, the
   finding lifecycle, notifications, budgets per period and upgrades without
   downtime.

**Why this order:** precision decides whether this works, not scale.
Maintainers already receive many unverified AI-generated reports and learn to
ignore whoever sends them, so a swarm that sends noise does harm. And scale
is easier to design once real swarm runs show where the platform breaks.

## The main use case: vulnerability swarms

The platform exists first for this: **running a large swarm of CLI agents in
sandboxes against the same codebase to find vulnerabilities, confirm them,
and run tests that prove them.**

Given one repository at one commit, the platform:

1. **Fans out** hundreds of CLI agents over it, each in its own sandbox with
   its own copy of the code, each with a focus (a subsystem, an entry point, a
   bug class) and a model.
2. **Finds:** agents read the code, run it, and report candidate
   vulnerabilities as structured findings, with the evidence that led there.
3. **Detects and confirms:** findings from different agents are merged when
   they describe the same issue, and each one gets a separate verification
   run that tries to reproduce it from scratch.
4. **Tests:** agents run the project's own test suite, and write and run a
   proof-of-concept test for each finding, against the same codebase, in an
   isolated sandbox. A finding counts as confirmed only when its test shows
   it.
5. **Reports:** confirmed findings with severity, location, the
   proof-of-concept, the trajectory that found it, and what the hunt cost.

The goal is for this to be **the central place where these experiments are
run, and run reliably**: the same repo, agents, models and settings give a
comparable result every time; every finding can be traced back to the
agent's exact steps; failures of the platform itself are never confused with
failures of the agents; and a swarm of a thousand agents is as easy to
launch, watch and trust as a single one.

### Always on: a security layer for a codebase

*Priority 4: comes after the swarm has proven itself (see Priority order).*

Scale is one benefit; the other is that the platform is built to **run 24/7**.
A swarm doesn't have to be a one-off audit. Pointed at a repository and left
running, the platform becomes a **continuous security layer** for that
codebase, checking it all the time instead of once a quarter:

- **On every change:** a new commit or pull request triggers a swarm focused
  on what changed, so a vulnerability is caught close to when it was
  introduced, while the author still remembers the code.
- **On a schedule:** regular deep sweeps of the whole codebase catch what
  change-focused runs miss, and re-check old findings as the code moves.
- **Over time:** findings have a history: when each was first seen, whether
  it is still present, when it was fixed, and whether it came back. A fixed
  finding's proof-of-concept test keeps running, so a regression is caught.
- **Out of the way:** new confirmed findings are pushed to where the team
  works (a pull request comment, an issue, a message), and nothing else is.
  No one has to watch a dashboard for the platform to be useful.

Running unattended changes what the platform must be: it has to heal itself,
stay inside its budget without supervision, and never lose or silently drop
work. Those requirements are in section 7 below.

### Evaluation serves the main use case

To trust a swarm, you need to know which agents and models are good at this
work. So the same engine also runs evaluations: "how well does this agent
with this model find these known vulnerabilities?" Run a benchmark of seeded
or historical bugs, compare models and agents, catch regressions, and find
out why an agent missed what it missed. The results decide which agents go
into the next swarm.

Both are the same thing underneath: many isolated agent runs on a set of
tasks, each observed, each judged.

## The problem

Running one agent on one task is easy. Running thousands of them, fairly,
safely, and in a way you can learn from, is not:

- **Agents are untrusted code.** They run shell commands, install packages
  and reach the network. They need real isolation, and must never see a real
  API key.
- **Results are noisy.** The same model passes a task on one seed and fails
  on the next. Comparisons need many runs, held to identical conditions.
- **A score says *that* a model failed, not *why*.** Without the agent's
  full trajectory (every model call, every tool call, every log line), a
  failure can't be explained or fixed.
- **Not every failure is the model's fault.** An image that failed to pull,
  a timeout, or a spent budget must never be counted as "the model got it
  wrong", or every benchmark is wrong.
- **Scale breaks naive designs.** A queue, a log pipeline or a database that
  works for 10 runs falls over at 1,000 concurrent ones.

## Who it's for

- **Security teams and researchers running vulnerability swarms**, who point
  many agents at a codebase and need to run them, watch them live, check
  every finding with a test, and get a report they can act on. This is the
  primary user.
- **Teams who want their codebase watched continuously**, who connect a
  repository once and get told about new confirmed vulnerabilities as they
  appear, without running anything by hand.
- **Someone evaluating models or agents for this work**, who wants to write
  a short config, run it on hundreds of tasks across several models, and get
  a results matrix plus the reason behind every miss.
- **Someone building an agent**, who wants to know whether a change made it
  better or worse, on which tasks, and why.
- **Several teams sharing one deployment**, each isolated from the others,
  each with its own keys, budgets and limits.

## What it must do

This is the full destination. The order it is built in is in
[Priority order](#priority-order): step 1 needs only a small part of sections
1, 3, 5 and 6; most of sections 2, 4 and 7 come in steps 3 and 4.

### 1. Easy to set up and configure

- One command brings up the whole platform locally.
- One YAML file defines an experiment: tasks x agents x models x seeds, with
  budget, time limits and sandbox policy. Validation errors point at the
  exact line.
- Any agent that runs as a command-line program works, unmodified, if it
  follows a small contract: read the task from known files, write results to
  a known folder, use the provider base URLs it is given.
- Tasks are plain files (a prompt, an optional repo at a commit, a check
  command), so task sets live in git and can be reviewed like code.

### 2. Very high scale

- **1,000+ sandboxes running at once**, across many machines.
- Adding capacity means starting more runner processes; nothing else changes.
- A crashed runner loses nothing: its work is picked up elsewhere, and its
  leftover sandboxes are cleaned up.
- One tenant's huge experiment never starves another tenant's small one.
- Logs and traces are batched, so observability doesn't become the
  bottleneck.

### 3. Complete observability

- **Every model call** is recorded without changing the agent: the platform's
  gateway sits between the sandbox and the provider, and records tokens,
  cost, latency, tool calls and errors.
- **Every log line** streams live, and can be replayed later.
- **Every file** the agent leaves in its output folder is kept.
- **Every finding traces back** to the exact model calls, commands and files
  that produced it.
- **Every failure has a cause**, classified as one of: the agent failed, it
  timed out, it ran out of budget, or the infrastructure failed. Only the
  first counts against the model.
- **The fleet is visible**: which runners are alive, how full they are, and
  what each sandbox is doing.
- Later: an automatic explanation of *why* each failed run failed, rolled up
  per model ("model X keeps editing the wrong file").

### 4. Safe by default

- Each run is a fresh, locked-down container: no extra privileges, limits on
  CPU, memory and processes, and **no network unless asked for**. With
  network, it can reach only the gateway.
- **Sandboxes never hold real provider keys.** Each run gets a throwaway key
  that only works through the gateway, only for that run, and dies when the
  run ends.
- Strong isolation (gVisor) is available for hosts that run different
  tenants' code side by side.
- Tenants are isolated at every layer: API keys, every query, and the
  database itself (row-level security). Another tenant's data returns "not
  found", never "forbidden".
- Budgets are enforced while the run is in progress, not discovered on the
  invoice.

### 5. Honest evaluation

- The agent's exit code never decides success. **Graders do**: a check
  command today; an LLM judge and proof-of-concept reproduction later.
- "Couldn't grade" is different from "failed".
- Every run has a fingerprint of everything that decides its behaviour, so
  results compare across experiments, and identical runs can be recognised.
- Results are shown as a matrix: tasks against agent/model pairs, aggregated
  over seeds, with pass rate and cost per cell.

### 6. Built for the swarm

What the main use case needs from the platform, beyond the points above:

- **Many agents, one codebase.** The repository is fetched once per host and
  cached; every sandbox gets its own writable copy, so agents can build, run
  and break the code without touching each other.
- **Findings are first-class records,** not lines buried in a log: location,
  vulnerability class, severity, evidence, the agent and model that found it,
  and the trial it came from.
- **Deduplication** across agents, so a hundred agents finding the same bug
  produce one finding with a hundred confirmations, not a hundred reports.
- **Verification runs:** each finding gets a fresh sandbox that builds the
  code and runs its proof-of-concept test. Unconfirmed findings are kept but
  marked as such.
- **Live swarm view:** how many agents are running, stuck or done; findings
  as they arrive; cost so far against the budget.
- **A report** per swarm: confirmed findings, their tests, and the
  trajectories behind them, ready to hand to whoever fixes them.

### 7. Runs 24/7, unattended

- **Triggers:** swarms start from repository events (push, pull request) and
  from schedules, not only from someone typing a command.
- **Change-focused runs:** a run triggered by a change focuses its agents on
  the changed code and what it touches, so continuous checking costs a
  fraction of a full sweep.
- **Finding lifecycle:** each finding is tracked across runs as new, still
  present, fixed or regressed, matched by what it is rather than by which
  run found it.
- **Notifications** go out only for new confirmed findings and regressions.
- **Self-healing:** crashed runners, stuck sandboxes and expired leases are
  recovered automatically; work is retried, not lost.
- **Budgets per period**, per tenant and per repository, so an always-on
  watch can't run up an unbounded bill. When a budget runs out, runs are
  paused and someone is told, not silently skipped.
- **Health of the platform itself:** it reports when it is falling behind
  (queue growing, runs failing for infrastructure reasons), so a quiet
  platform means "nothing found", never "not running".
- **Upgrades without downtime:** runners drain and restart one at a time,
  and in-flight work survives a deploy.

## Core concepts

| Concept | Meaning |
|---|---|
| Tenant | A team using the platform. Owns everything below; sees nothing of other tenants. |
| Task | A prompt, an optional repo at a commit, and a check command. |
| Runtime | An agent packaged as a container image that follows the harness contract. |
| Agent | A runtime plus the models to try it with. |
| Experiment | Tasks x agents x models x seeds, plus budget, limits and sandbox policy. |
| Trial | One sandboxed run of one task by one agent, model and seed. The unit of everything: scheduling, isolation, tracing, grading, cost. |
| Trajectory | Everything a trial did: model calls, log lines, output files. |
| Grade | A grader's verdict on a trial: passed, failed, or couldn't grade. |
| Swarm | An experiment that fans many agents out over one codebase to hunt for vulnerabilities. |
| Finding | A vulnerability an agent reported: location, class, severity, evidence, its source trial, and whether a verification test confirmed it. |
| Watch | A repository connected for continuous checking: its triggers, schedule, budget and where notifications go. |
| Runner | A process on a host that takes trials from the queue and runs them in sandboxes. |
| Gateway | The only route from a sandbox to a model provider. Swaps the throwaway key for the real one and records the call. |

## Decisions

- **Agents are black boxes.** The platform never parses an agent's
  internals; it learns everything from the gateway, the workspace and the
  logs. Any CLI agent works.
- **One trial is one sandbox run of one task.** No multi-step workflow
  engine for now; a multi-step agent manages its steps inside its own run.
- **Tenant-aware from the first line of code:** every record belongs to a
  tenant, so multi-tenancy is never bolted on later. Hardening it (row-level
  security, quotas, gVisor) waits for priority step 3.
- **Postgres first.** It is the queue (leases with `SKIP LOCKED`), the store
  and the trace store, until measurements show a piece has outgrown it.
- **Measure before optimizing.** Warm sandbox pools, ClickHouse and other
  scale work come only when a measurement asks for them.

## Not goals (for now)

- A workflow or DAG engine.
- Training or fine-tuning models.
- Hosting models; the platform calls providers.
- A marketplace of agents or benchmarks.
- Billing. Budgets and cost tracking exist to limit and explain spend, not to
  charge anyone.

## How we know it works

The platform is doing its job when the following hold, checked in priority
order:

**Priority 1: the swarm finds real vulnerabilities**

1. The hello experiment runs end to end: `greet` passes and `greet-fail`
   fails in the results matrix, and each trial's logs and grades are visible.
   (This checks the plumbing the swarm runs on.)
2. A swarm of 10 to 20 CLI agents, run against a repository at the commit
   before a known vulnerability was fixed, finds that vulnerability. Its
   proof-of-concept test passes at the vulnerable commit and fails at the
   fixed one.
3. The swarm's report lists deduplicated findings, each marked confirmed or
   unconfirmed by a test run in a sandbox, each traceable to the agent run
   that found it, with the false-positive count and cost per confirmed
   finding.

**Priority 2: new vulnerabilities, reported responsibly**

4. Confirmed findings in repositories with no known answer are reported
   privately to their maintainers, and maintainers accept them.
5. Running the same swarm twice on the same commit, with the same agents and
   models, gives comparable results, and the differences can be explained
   from the trajectories.

**Priority 3: scale and hardening**

6. A real benchmark (tens of tasks, a few models, several seeds) runs through
   real providers, with every model call visible and cost matching the
   provider's numbers.
7. 1,000 trials run concurrently across several runners. Killing a runner
   loses no work, and the measured overheads (claim latency, gateway latency,
   trial startup) are written down.
8. A swarm of hundreds of CLI agents runs against one real repository with
   the same guarantees as in point 3.
9. Two tenants share a deployment and neither can see, spend or slow down the
   other's work.
10. A new user goes from clone to a graded experiment in under 15 minutes,
    following the README.

**Priority 4: always on**

11. A repository stays connected for weeks with nobody tending the platform.
    A commit that introduces a known vulnerability produces a confirmed
    finding and a notification within hours, and when the fix lands, the
    finding is marked fixed and its test keeps guarding against a
    regression.

The step-by-step build is in [BUILD_GUIDE.md](BUILD_GUIDE.md). Where the two
disagree, the priority order in this document wins.
