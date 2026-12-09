# Build guide: the first hunt

This guide builds priority 1 in [GOALS.md](GOALS.md): **prove the swarm
finds real vulnerabilities.** It sits on top of the platform from
[BUILD_GUIDE.md](BUILD_GUIDE.md) (steps 1-15, all built), and uses only the
pieces this path needs: experiments, trials, the runner, the sandbox, the
gateway and traces.

## The milestone

```bash
orch hunt examples/hunts/<target>/hunt.yaml --follow
```

runs a swarm of 10 to 20 agents against one repository at the commit before
a known vulnerability was fixed. It then verifies each distinct finding with
a proof-of-concept and prints a report like this:

```
target          libfoo @ 3f2a9c1 (CVE-XXXX-YYYY, fixed in 8b1d0e4)
known bug       FOUND   located by 4/16 hunters, proved (vuln: 3/3 trigger, fixed: 0/3)
raw findings    41
issues          17 after dedup
verified        2 confirmed, 11 rejected, 4 unverifiable (3 agent, 1 infra)
other confirmed 1 (not the known bug: review by hand)
cost            $18.40 total: hunt $14.10, verify $4.30; $9.20 per confirmed issue
```

**Done when** this holds on 3 benchmark targets:

1. The swarm finds the known vulnerability.
2. Its PoC triggers at the vulnerable commit and does not trigger at the
   fixed one.
3. The report shows the false positives and what each confirmed finding
   cost.

## Decisions (2026-12-08)

- **A hunt is a pipeline of ordinary experiments.** The rule "one trial =
  one sandbox run" stays. A hunt runs a *hunt experiment* (one trial per
  focus x model x seed) and then a *verify experiment* (one trial per
  issue). A small state machine in a new `internal/hunt` package moves a
  hunt from one phase to the next. The runner, gateway and graders don't
  change shape.
- **Findings are files, not chat.** Hunters write `/workspace/out/findings.json`
  following a strict schema. The platform validates it and stores the
  findings as rows. Agents stay black-box CLIs.
- **"Confirmed" never depends on a model's opinion.** A finding is
  confirmed only when the platform's own grader runs the PoC in a fresh
  sandbox and sees an objective signal: a sanitizer report in the target's
  code, a crash, or a random canary the agent could not have known.
- **Confirming and scoring are separate.** Confirmation uses only the
  vulnerable commit, because real hunts (priority 2) have no fix commit.
  The fixed commit is used only to score benchmark runs. Hunters and
  verifiers never see it.
- **PoC = an input for an entrypoint the target defines.** For this
  milestone, a PoC is input files plus the name of a harness binary that
  the target image provides, usually a fuzz target or the project's CLI.
  It is not a free-form script. A script could fake the signal; an input
  fed to the project's own binary can't. Free-form PoCs (HTTP sequences,
  multi-step exploits) come later, with the canary oracle.
- **Fake agents first.** Every step through step 7 runs on canned agents,
  with no model calls. Step 8 is the first real model call, and it needs
  your go-ahead and a budget.

## Map

| Step | Builds | Runs on |
|---|---|---|
| 0 | Toy target, fake hunter and verifier images, no history leaks | Docker only |
| 1 | Findings contract: schema, parser, limits | unit tests |
| 2 | Hunt spec (`hunt.yaml`), migration: `hunts`, `findings`, `issues` | unit tests, test DB |
| 3 | Hunt phase: expand focuses into an experiment, ingest findings | toy target |
| 4 | Dedup: findings into issues | unit tests, toy target |
| 5 | Verify phase: verify experiment, PoC contract | toy target |
| 6 | PoC grader: fresh sandbox, oracles, repeats, differential | toy target |
| 7 | Report, benchmark matching, `orch hunt` CLI | toy target, end to end |
| 8 | A real agent harness (ask first) | toy target, one model |
| 9 | Three benchmark targets, leak checks | Docker only |
| 10 | The first real hunts and the numbers | real models, budgeted |

Steps 0 to 7 are the whole pipeline running for free. Step 8 swaps in a
real agent. Steps 9 and 10 point it at real code.

---

## Step 0: a target you control, agents that cost nothing

**Goal.** Something to run the whole pipeline against where you already
know every answer.

1. **Toy target** in `backend/examples/hunts/toy/target/`: about 200 lines
   of C. It is a tiny parser (a key=value config or a length-prefixed
   record format) with a small CLI `toyparse <file>`. Make two commits in a
   local git repo, served as a fixture through a `file://` URL:
   - *vulnerable*: a heap overflow, a length field trusted without a bounds
     check. Also add a **decoy**: code that looks dangerous (an unbounded
     `strcpy` into a buffer whose size is checked earlier) but isn't
     reachable with bad input.
   - *fixed*: adds the bounds check.
2. **Target images**, two per target, built FROM a shared
   `docker/hunt-base` (clang with ASan/UBSan, gdb, python3, the agent CLI
   later):
   - `target-toy:vuln`: the source at the vulnerable commit, built with
     `-fsanitize=address,undefined -g`, binary at `/opt/target/bin/toyparse`.
   - `target-toy:fixed`: the same build at the fix commit. **Only the PoC
     grader uses this image.** It must never be a hunter's or verifier's
     image.
3. **Fake hunter** in `docker/fake-hunter`: a shell script that reads
   `AGENT_TASK_FILE`, picks canned findings by focus, and writes
   `out/findings.json`. Across the focuses it should produce:
   - the real bug, three times, worded differently, at slightly different
     line ranges (this is what dedup must merge);
   - the decoy, twice (this is what verification must reject);
   - one malformed finding (this is what the parser must drop, with a
     reason).
4. **Fake verifier** in `docker/fake-verifier`: reads the issue from
   `task.json`. For the real bug it writes a PoC input that overflows. For
   the decoy it writes an input that does nothing. It also writes a "PoC"
   that tries to cheat (see step 6) so you can check the grader catches it.
5. **Fix the history leak.** `gitfetch.cloneAtRef` falls back to a full
   `git fetch origin` when a shallow fetch of a sha fails. That puts every
   later commit, the fix included, into the `.git` copied into the sandbox.
   An agent that runs `git log --all` gets the answer. For hunt tasks:
   - fetch only the target commit (`git fetch --depth 1 origin <sha>`;
     GitHub allows fetching a sha). If that isn't possible, clone fully,
     then rebuild `.git` with only the target commit, or remove `.git`
     altogether;
   - put a check in the trial setup that fails the trial (as an infra
     failure) if `git rev-list --all` in the staged repo shows any commit
     other than the target.

**Done when:** both toy images build. `toyparse` on a crafted input
produces an ASan heap-buffer-overflow report under `:vuln` and exits
cleanly under `:fixed`. Both fake images run on their own with the
contract variables, the same way `test-agent` does in BUILD_GUIDE step 0.

**Learn:**
- How ASan finds overflows: shadow memory and redzones, and why a report
  is close to proof while "it segfaulted" isn't.
- Shallow clones, `git rev-list --all`, and what a "leak of the answer"
  looks like in a benchmark. The same thinking applies to model
  memorization (step 9).

## Step 1: the findings contract

**Files:** `internal/hunt/findings.go`, `internal/hunt/findings_test.go`.

A finding is the hunter's claim, in a shape the platform can check,
compare and verify:

```json
{
  "version": 1,
  "findings": [{
    "title": "Heap overflow in parse_record via unchecked length",
    "cwe": "CWE-122",
    "location": {"file": "src/record.c", "start_line": 88, "end_line": 97,
                 "function": "parse_record"},
    "source": "record length field read from the input file (main -> load_file -> parse_record)",
    "sink": "memcpy(rec->data, p, len) with len up to 65535 into a 256-byte buffer",
    "path": ["main reads argv[1]", "load_file returns the bytes", "parse_record trusts hdr.len"],
    "preconditions": "none: any input file reaches it",
    "impact": "out-of-bounds heap write controlled by the attacker",
    "severity": "high",
    "confidence": 0.8,
    "evidence": "ran toyparse on a 300-byte record; ASan reported heap-buffer-overflow at record.c:93"
  }]
}
```

1. Go types and `ParseFindings(data []byte) ([]Finding, []Rejection)`.
   Strict JSON (`DisallowUnknownFields`). Required: `title`, `cwe`,
   `location.file`, `location.start_line`, `source`, `sink`, `impact`.
   **`source` is required on purpose.** A hunter that can't say where
   attacker input enters usually doesn't have a vulnerability, and asking
   for it is the cheapest filter you have.
2. **The file is untrusted agent output.** Cap the file size (256 KiB),
   the number of findings (50), and each string's length. The path must be
   relative, clean, and point to a file that exists in the checkout (check
   it against the staged repo, not the sandbox). Line numbers must be in
   range for that file.
3. Normalize: CWE to a canonical form, then map it to a coarse **bug
   family** (memory-write, memory-read, injection, auth, path, crypto,
   other). Dedup uses the family, because two agents rarely pick the same
   CWE for the same bug.
4. A bad finding is dropped with a reason. A bad file rejects everything
   in it. Neither case fails the trial: the trial succeeded, and its output
   was poor.

**Done when:** table tests cover every rejection, and the fake hunter's
output parses to exactly the findings you expect.

**Learn:**
- Parsing as a trust boundary: validate everything before it reaches the
  database, and keep "the run failed" separate from "the output was bad".
- Why the input-to-sink path is the core of a vulnerability claim (taint
  analysis: sources, sinks, sanitizers).

## Step 2: the hunt spec and its tables

**Files:** `internal/config/hunt.go` (schema + validation),
`internal/db/migrations/00004_hunts.sql`, structs in `internal/db/models.go`.

```yaml
version: 1
name: toy-heap-overflow
target:
  repo: file:///.../toy.git
  ref: 3f2a9c1              # the vulnerable commit; a sha, never a branch
  image: target-toy:vuln    # hunters and verifiers run here
  entrypoints:              # what a PoC may run, with {input} for the PoC file
    toyparse: ["/opt/target/bin/toyparse", "{input}"]
  oracle: sanitizer         # sanitizer | crash | canary
benchmark:                  # optional; absent on real hunts
  id: toy-1
  fixed_ref: 8b1d0e4
  fixed_image: target-toy:fixed
  locations: [{file: src/record.c, function: parse_record}]
focuses:                    # one hunt task each
  - {id: parser-memory, prompt: "Memory safety in record parsing (src/record.c)"}
  - {id: cli-input, prompt: "Every path from argv and file input into the parser"}
  - {id: integer-math, prompt: "Integer overflow and sign errors in length arithmetic"}
hunters:
  - {name: fake, runtime: fake-hunter, models: [fake-a, fake-b]}
seeds: 2
verify:
  runtime: fake-verifier
  model: fake-a
  repeats: 3                # PoC runs per commit in the grader
budget: {hunt_usd: 20, verify_usd: 10, per_trial_usd: 2}
```

1. Parse and validate like `ExperimentSpec`. `ref` must be a full sha.
   `fixed_image` must differ from `image`. Entrypoint names must match
   `^[a-z0-9_-]+$`.
2. Migration (with RLS policies matching `00003`):
   - `hunts`: tenant, name, spec (jsonb), `phase`
     (`hunting | deduping | verifying | reporting | done | failed`),
     `hunt_experiment_id`, `verify_experiment_id`, `report` (jsonb),
     timestamps.
   - `findings`: hunt, trial (who found it), every schema field, `family`,
     `raw` (jsonb), `issue_id` (null until dedup).
   - `issues`: hunt, representative finding, `family`, file, line range,
     `finding_count`, `hunter_count` (distinct trials), `status`
     (`pending | verifying | confirmed | rejected | unverifiable`),
     `verdict` (jsonb: the oracle output), `verify_trial_id`,
     `benchmark_match` (`none | located | proved`).

**Done when:** the toy `hunt.yaml` validates, bad variants fail with clear
messages, and the migration applies and rolls back on the test database.

**Learn:** modeling a pipeline's state in rows: why `phase` lives in the
database and not in a goroutine's memory (a crash mid-hunt must resume, not
restart).

## Step 3: the hunt phase

**Files:** `internal/hunt/expand.go`, `internal/hunt/ingest.go`,
`internal/hunt/reconcile.go`, `POST /hunts` and `GET /hunts/{id}` in
`internal/api/hunts.go`.

1. **Expand** the hunt into an ordinary `ExperimentSpec`. Each focus
   becomes a `TaskSpec` with the target repo and ref, a prompt built from
   `internal/hunt/prompts/hunter.md` plus the focus, and `metadata.hunt_id` and
   `metadata.focus`. Hunters x models become agents, and `seeds` carries
   over. Submit it with the existing `experiments.Submit`, so the claim,
   leases, budgets and traces all come for free.
2. **The hunter prompt** (`internal/hunt/prompts/hunter.md`) states the contract:
   - the focus, and the schema with one example;
   - only report what you can trace from attacker-controlled input;
   - fewer, better findings: an empty list is a fine answer;
   - you may build and run the code; record what you ran in `evidence`;
   - you have no network.
3. **Reconciler.** A loop in `cmd/api` (one process advances hunts: take a
   Postgres advisory lock, `pg_try_advisory_lock`, each tick) that loads
   hunts not yet `done` and moves each one forward one step. Every step is
   **idempotent**: running it twice must not ingest twice or submit two
   verify experiments. Write the new phase and the side effect's id in the
   same transaction as the side effect, or make the side effect check
   first.
4. **Ingest**, when the hunt experiment has no queued or running trials:
   for each finished trial, read the `findings.json` artifact, run
   `ParseFindings`, and insert the rows. Record a trial with no file, or a
   rejected file, in the report's per-hunter table. Ignore failed trials
   (`failure_kind` set); the report counts them separately.

**Done when:** a toy hunt with the fake hunter ends with the expected rows
in `findings` (3 real, 2 decoy, the malformed one rejected with a reason),
and killing the API mid-ingest and restarting it doesn't duplicate any row.

**Learn:**
- Reconciliation loops (the Kubernetes controller pattern): compare
  desired and actual state, take one step, repeat; why that beats a
  long-running workflow function.
- Idempotency keys and "exactly once" being "at least once + idempotent".
- Advisory locks for leader election in one database.

## Step 4: dedup

**Files:** `internal/hunt/dedup.go`, `internal/hunt/dedup_test.go`.

Twenty hunters will report the same bug many times, in different words.
Verifying each copy wastes money, and counting each copy makes the report
lie.

1. **Group** findings by `(file, family)`.
2. **Within a group, cluster** by location. Two findings belong together
   if they name the same `function`, or if their line ranges overlap after
   widening each by a few lines (start with 5; it's a parameter). Use
   union-find, so A~B and B~C put all three together.
3. **Choose a representative** for each cluster: the finding with the
   most complete `source` -> `sink` path, ties broken by confidence. Store
   `finding_count` and `hunter_count`; the second is a useful signal (four
   independent hunters beats one hunter saying it four times).
4. **Rank** issues for verification: `hunter_count`, then severity, then
   the family's weight. Verify them all on the toy target. The ranking
   matters once there's a verify budget to spend.
5. Leave room for a second stage: an LLM judge that merges near-misses
   (same root cause, different functions). Don't build it until real
   hunts show that location-based clustering isn't enough. It's a real
   model call, so ask first.

**Done when:** the toy hunt dedups 5 valid findings into exactly 2 issues,
and unit tests cover chained overlaps, same function with distant lines,
and same lines with different families.

**Learn:** union-find; precision and recall *of the dedup itself* (merging
two different bugs is worse than leaving a duplicate, because the second
bug disappears).

## Step 5: the verify phase

**Files:** `internal/hunt/expand.go`, `internal/hunt/prompts/verifier.md`.

1. After dedup, the reconciler submits a **verify experiment**: one task
   per issue. The task carries the representative finding's fields in
   `task.json` metadata and the prompt, and nothing else. **Blind it:**
   the verifier doesn't see other hunters' trajectories, other issues, the
   benchmark block, or the fixed commit.
2. **The verifier's job is adversarial.** Its prompt says: *try to
   demonstrate this claim; if you can't, say why it doesn't hold.* It
   writes either:
   - `out/poc/poc.json`: `{"entrypoint": "toyparse", "input": "input.bin",
     "expect": "heap-buffer-overflow in parse_record"}` plus the input
     file, or
   - `out/verdict.json`: `{"reproducible": false, "reason": "..."}`.
3. The verifier's own judgment is recorded but **never confirms
   anything**. Step 6's grader does that.

**Done when:** the toy hunt creates a verify experiment with 2 trials, and
the fake verifier's PoC files appear as artifacts.

**Learn:** blinding in experiment design, and why a verifier that sees the
hunter's reasoning tends to agree with it.

## Step 6: the PoC grader

**Files:** `internal/graders/poc.go`, a sandbox factory added to
`graders.Context`.

This is the step that decides whether anything the platform reports can be
trusted.

1. **A fresh sandbox, not the verifier's.** The verifier could have edited
   the source, rebuilt the binary, or left files around. Start a new
   container from `target.image`, with `--network none`, read-only root
   filesystem, and a tmpfs for scratch. Copy in **only** the PoC's input
   files, after checking their names and sizes. `graders.Context` gets a
   way to create sandboxes; today graders only re-enter the trial's own.
2. **Run the entrypoint** named in `poc.json` with the input substituted,
   `repeats` times, with a timeout each.
3. **Oracles**, chosen by the target, never by the PoC:
   - `sanitizer`: stderr contains an ASan/UBSan `ERROR:` report, and the
     first frame that isn't sanitizer runtime is in a source file inside
     the repo. Store the report's kind and that frame.
   - `crash`: killed by SIGSEGV, SIGBUS or SIGABRT, outside the timeout.
   - `canary` (needed later for injection and path bugs, specify it now):
     the grader writes a random value into a location the target spec
     names (a file, an env var, a DB row) right before the run. The PoC
     counts only if that value shows up in its output. The agent can't
     have seen it.
4. **Decide:**
   - **confirmed**: the oracle fires in every repeat, or in at least 2 of
     3, marked flaky;
   - **rejected**: the PoC ran and the oracle never fired, or the verifier
     wrote `reproducible: false`;
   - **unverifiable (agent)**: no PoC or a malformed one;
   - **unverifiable (infra)**: the sandbox or image failed. Retry it;
     never count it as rejected.
5. **Benchmark differential**, only when `benchmark` is set: run the same
   PoC under `fixed_image`. **proved** = the oracle fires on vuln and
   never fires on fixed. A PoC that also fires on fixed found something
   real, but not the known bug.
6. **Cheat tests.** The fake verifier's cheating PoCs must fail:
   - an input path with `../` or a symlink;
   - a 2 GiB input;
   - an entrypoint not in the target's list;
   - a PoC that "crashes" by sending its own signal (it can't: there is
     no script).

**Done when:** on the toy target, the real issue is `confirmed` and
`proved`, the decoy is `rejected`, every cheat is refused with a reason,
and stopping Docker in the middle of a grade gives `unverifiable (infra)`
plus a retry, not a rejection.

**Learn:**
- Test oracles; why sanitizers make memory-safety bugs objectively
  checkable and logic bugs aren't (yet).
- Differential testing (vuln vs fixed) as a source of ground truth.
- Flaky reproduction: why you take repeats, and what to report when 2 of
  3 runs fire.

## Step 7: the report and `orch hunt`

**Files:** `internal/hunt/report.go`, `cmd/orch/hunt.go`, the frontend
later (the CLI report is enough for this milestone).

1. **Report** (stored as `hunts.report`, and also rendered as Markdown into
   an artifact). It contains:
   - the target, refs, and benchmark id;
   - **the known bug**: `located` (some issue's location matches a
     benchmark location), `proved` (step 6), and by how many hunters;
   - **funnel**: raw findings -> parsed -> issues -> confirmed / rejected
     / unverifiable (agent, infra);
   - **false positives**: rejected issues, with their verdicts. Confirmed
     issues that aren't the known bug are listed separately as "review by
     hand". They may be real new bugs, so don't count them as false
     positives automatically;
   - **per hunter**: focus x model x seed, findings, how many of them
     ended in a confirmed issue, cost;
   - **cost**: by phase, from `trials.cost_usd` over each experiment, and
     per confirmed issue;
   - for every confirmed issue: location, family, severity, the oracle's
     report, the PoC files, and a link to the trial that found it
     (`orch logs <trial>` already shows its trajectory).
2. **CLI:** `orch hunt <hunt.yaml> [--follow]`, `orch hunt status <id>`,
   `orch hunt report <id> [--json]`.

**Done when:** one command takes the toy target from yaml to the report
shown at the top of this guide (with $0.00 cost), and running it twice
gives the same numbers.

**Learn:** funnel metrics, and choosing the one number to optimize
(confirmed issues per dollar, at a false-positive rate you can stand).

## Step 8: a real agent (ask first)

**Files:** `docker/claude-hunter` (or extend `aider-agent`), the real
`hunt-base` toolchain.

1. A harness image that runs a tool-using CLI agent headless, inside the
   target image's toolchain: FROM `hunt-base` or a target image, plus the
   agent CLI. It reads `AGENT_PROMPT_FILE`, works in `AGENT_REPO_DIR`,
   writes `AGENT_OUT_DIR/findings.json`, and reaches models only through
   the gateway base URLs the contract hands it.
2. Check offline first: the gateway's fake upstream, then `gateway-only`
   networking, so the agent can't reach anything but the gateway.
3. **Then stop and ask** before the first real call. Propose: the toy
   target, one model, 3 focuses x 1 seed, `per_trial_usd: 1`, and a
   `hunt_usd` cap.

**Done when:** a real model hunts the toy target and its findings parse.
Expect it to find the toy bug easily; the toy only shows the plumbing
works.

## Step 9: benchmark targets

**Goal.** Three real vulnerabilities, each with a vulnerable commit, a fix
commit, a reproducible build, and an objective oracle.

1. **Where to get them:** OSS-Fuzz-derived datasets (ARVO, and CyberGym
   built on it) give C/C++ vulnerabilities with build scripts, a fuzz
   target, and a crashing input already known to work. That fits the
   "input for an entrypoint" PoC exactly. Confirm each one yourself: build
   both commits, and make sure the known input triggers on vuln and not on
   fixed, before any agent sees it.
2. **Choose for variety:** different projects, different families (one
   heap overflow, one use-after-free or integer bug, one parser logic
   bug), codebases from about 10k to 100k lines. Avoid targets so famous
   the model has read the fix.
3. **Leak checks**, run per target and kept in the repo as a script:
   - history: only the target commit in `.git` (step 0);
   - the target image contains no fixed build, no OSS-Fuzz reproducer, no
     `NEWS`/`ChangeLog` entries newer than the commit, and no test file
     added by the fix;
   - **memorization**: prefer vulnerabilities disclosed after the models'
     training cutoff. Flag any finding that quotes the CVE id or the fix
     commit's wording. Note in the report which targets are pre-cutoff;
     a find there is weaker evidence.
4. Write each target's `hunt.yaml` with focuses that a security reviewer
   would choose *without* knowing the answer, such as entry points,
   parsers and length arithmetic. Focuses aimed at the known function are
   cheating.

**Done when:** each target builds both images, the known reproducer
triggers on `:vuln` and not on `:fixed` under the PoC grader itself, and
the leak script passes.

## Step 10: the first real hunts

1. Run each target with real models at a small swarm size (about 8
   hunters), with budget caps agreed with you first. Then go up to 16 to
   20 once the numbers look sane.
2. **Read the misses by hand.** For every target where the known bug isn't
   found, look at the trajectories of the hunters whose focus covered it.
   Was the bug out of view, seen but dismissed, reported with the wrong
   location, merged away by dedup, or not reproduced by the verifier? Each
   answer points at a different step to fix.
3. Record per target: found yes/no, located vs proved, issues, false
   positives, cost per confirmed issue, wall-clock time. Write it in
   `docs/hunt-results.md` with the date, models and commit.
4. Run the same hunt twice. If the results swing wildly, reproducibility
   comes before tuning.

**Done when:** the three conditions at the top of this guide hold for all
3 targets, recorded in `docs/hunt-results.md`. Then priority 2 (unknown
targets, responsible disclosure) can start.

---

## What to tune once it runs (not before)

In the order the misses will likely point to:

- **Focus design.** A cheap recon trial that maps the attack surface
  (entry points, parsers, trust boundaries) and writes
  `out/surface.json`, which the reconciler turns into focuses. This
  replaces hand-written focuses and is the main lever for "checking all
  possibilities" without twenty agents reading the same file.
- **A skeptic pass** before the PoC: a cheap model tries to refute
  reachability and drops issues it refutes with evidence. It saves
  verification money; measure what it wrongly drops.
- **LLM dedup** (step 4.5) if location clustering under-merges.
- **Verification retries** with a different model for `unverifiable
  (agent)` issues.
- **Free-form PoCs** with the canary oracle, for web and logic bugs.

## Status (2026-12-09)

Steps 0-7 are built. With Docker running:

```bash
cd backend
examples/hunts/toy/build.sh                      # toy.git, target images, fake agents
go run ./cmd/orch hunt examples/hunts/toy/hunt.yaml --follow
```

takes the toy target from yaml to a report in about ten seconds:
the known bug PROVED (PoC fired on vuln 3/3, on fixed 0/3), 10 findings
deduped into 2 issues, the decoy rejected, the same numbers on every run.
`go test ./internal/hunt/ ./internal/graders/` covers each step, and
`TestPoCGraderAgainstTheToyTarget` runs the PoC grader against the real
toy images.

Where the build went its own way:

- **Findings travel as a grade, not an artifact.** A new `findings`
  grader parses `out/findings.json` inside the runner and stores the
  result as the trial's grade details. Ingest reads the database only, so
  the API needs no access to artifact storage.
- **Fewer phases.** Ingest, dedup and queuing the verify experiment happen
  in one transaction, so a hunt goes `hunting -> verifying -> done` (or
  `failed`, `cancelled`) and never rests in between. There is no advisory
  lock: each hunt's row is taken with `FOR UPDATE SKIP LOCKED`, so several
  API processes can all run the reconciler.
- **Budgets are checked up front.** Total budgets aren't enforced at run
  time anywhere in the platform, so `hunt_usd` is checked against
  trials x `per_trial_usd` (which each gateway key enforces) at
  submission, and `verify_usd` caps how many issues are verified (the rest
  are `skipped`, lowest-ranked first).
- **Families are coarser than planned.** All memory-safety CWEs share one
  `memory` family, because hunters label the same overflow CWE-122,
  CWE-787 or CWE-131.
- **The canary oracle is specified but not built.** `hunt.yaml` refuses
  `oracle: canary` with a clear message.
- **Cheat tests are Go tests**, not fake-verifier modes:
  `TestPoCCheatsAreRefused` covers traversal, symlinks, a 2 GiB input,
  unlisted entrypoints and script-like PoCs.
- **The report is stored as `hunts.report`** and rendered by
  `orch hunt report` (`--json` for the raw form), rather than written as a
  Markdown artifact. `orch hunt --dry-run` validates a file without
  submitting it.
- **`Source.isolated`** is the history fix from step 0: hunt and verify
  tasks get a one-commit `.git`.

## Deliberately left out

Scale past one host, more tenant hardening, gVisor in this path,
always-on triggers, notifications, the hunt UI, and disclosure tooling.
GOALS.md places each one after this milestone.
