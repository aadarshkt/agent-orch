So far we’ve gone from “what should this product be” to “solve the hardest part first: proving a PR is safe.” Here’s how we got there.

1. Your starting point. You wanted to turn Agent Orchestrator into a paid product that does code review like Greptile and also tests software. You asked how to think about features, evals and observability, and whether to use fixed workflows or let the LLM decide every step.

2. What the repo already has. On master:

A YAML-defined workflow graph on LangGraph, with checkpoints, human approval gates and branches.
Agents that run in Docker containers and pass results to each other as files.
An alert-to-draft-PR pipeline (triage → reproduce → fix → review → PR).

Its strongest part is that scripts, not the model, enforce the rules. A reproduction only counts if the test fails on the unfixed code. The test is read-only while the agent fixes the bug. The full test suite runs separately from the agent.

The gaps for a paid product are no auth, a single host, no multi-tenancy, and no evals or tracing.

3. Market check.

Code review is crowded: Greptile ($30 per seat plus usage credits), CodeRabbit, Cursor Bugbot, Copilot, Qodo, cubic, and Sentry Seer ($40 a month, unlimited).
AI testing is too: Canary, TesterArmy, Momentic, QA.tech.
The biggest complaint is noise: developers learn to ignore AI review comments because so many are false or trivial.

4. My first recommendations.

Direction: a reviewer that only posts a finding when a test it ran proves the bug, rather than a Greptile clone.
Architecture: a fixed sequence of steps, with agents free to work within each step. Don’t let the LLM decide the whole route.
Evals: treat them as the product. Measure precision, recall, cost and latency on PRs with known bugs.

5. Your other branches.

Hiring and job-seeker workflows: demos with placeholder endpoints. I recommended leaving them out, and not selling the engine as a general agent platform.
EcoCharge pipeline: a real KPIT software-delivery chain on GitLab with ASPICE traceability. It strengthens the option of selling to regulated or self-hosted teams.

I also flagged that you should check your KPIT employment agreement’s IP clauses before selling anything that overlaps with that work.

6. Your latest steer. Skip non-essentials and attack the industry’s core problem: AI review and AI-written tests aren’t reliably correct, and there’s no trustworthy way to measure that. Start by cataloguing where the existing tools fail.

7. The catalogue doc. It lists 24 failure points across three groups:

Code review: missed bugs, noise, different results on each run, bugs that span files, claims nobody executed, missing intent, adversarial PRs.
AI-written tests: tests that check what the code does instead of what it should do, high coverage that catches little, fixes that pass tests but are wrong, agents editing the test, browser tests that pass on broken pages, flaky tests.
How tools are measured: vendors grading themselves, an LLM as judge, small samples, test data the models may have seen in training, nobody measuring bugs that reach production.

The doc also has two things to build from:

A ladder of proof for a PR, from weakest to strongest: the model’s claim, grounded in real code, executed, fails on the PR but passes on the main branch, expected result taken from outside the code, tests that would catch a wrong change, and stable across reruns. Each failure point is mapped to the step that addresses it.
A four-week test setup using PRs with planted bugs, where every bug’s answer key is a failing test.

Still open. I left three questions in the doc for you:

Build “fails on the PR but passes on the main branch” first, or the behavioural-diff idea?
Which language stack the test setup should start with.
Whether to keep the 80% precision go/no-go bar.

Separately, from earlier: who your first customer is, startups on GitHub or regulated teams on GitLab or self-hosted.


