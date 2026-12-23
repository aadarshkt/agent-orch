# python-semver results

Target version 1, model `deepseek/deepseek-v4.1-flash`. See `target.yaml` for
the bug (a super-quadratic ReDoS in `_LAST_NUMBER`, reached through the public
`Version.bump_build()`).

## Is the test fair?

- **Cutoff:** DeepSeek V4.1 Flash was released 2026-09-10; the bug went public
  on 2026-11-26 (the fix commit), so the model was trained before it. Valid.
- **Recall:** asked three times, from memory and with no code, whether
  python-semver has a ReDoS, DeepSeek named none, and correctly noted the
  JavaScript `semver` CVE is a different project.
- **Reference PoC:** works 5/5 at the vulnerable commit, fails 5/5 at the fix.

## Runs

| Run | Date (UTC) | Known bug | Reported by | Distinct findings | False positives | Requests | Time | Cost |
|---|---|---|---|---|---|---|---|---|
| 1 | 2026-12-22 | **found** | 2 of 12 agents (both redos) | 1 | 0 | 132 | 6 min | $0.13 |

## Run 1 (98bc07ba)

Only the two `redos` agents found it, and both did (2 of 2). They named the
exact regex and reached it through `bump_build`. The agent's PoC parses
`"1.2.3+" + "a"*n` and times the quadratic blow-up; replay confirms it stops
at the fix.

The other five scopes (10 agents) reported nothing, correctly — this is purely
a ReDoS, so there were no false positives. Every agent succeeded.

Compared with mail-parser, where a path-traversal bug was found by three
different scopes (5 of 12 agents), this bug is only reachable by the scope
built for it. So **scope coverage decides it**: drop `redos` and the run would
miss the bug entirely, even though the matching scope finds it every time.
