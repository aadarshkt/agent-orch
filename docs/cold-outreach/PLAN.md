# Cold Outreach Plan

Planning notes from the 2026-10-16 session, so a new session can pick up from here. The plan builds on the existing agent-orch engine (`backend/`).

## Goals

1. Grow software engineering skill to a confident, industry-ready level.
2. Ship a product that real people use, starting with me as the first user.

This is not a startup. Skip pricing, market sizing and "who pays" questions.

**Who writes what (because of goal 1):** I write the core logic myself (adapters, scoring, drafting, user separation, engine contracts). Claude reviews it like a demanding senior engineer and writes the tedious parts (OAuth, migrations, extra adapters, frontend plumbing). Bigger pieces get a short design note before any code.

## Ideas considered, in order

| Idea | Outcome |
|---|---|
| Generic agent orchestration platform | Already built (this repo). It becomes the engine underneath, not the product. |
| Skill marketplace | Dropped |
| Benchmark runner for agent setups (model + harness + skills + workflow) | Dropped for now |
| Managed agent service | Dropped |
| Hiring and upskilling feedback loop: find and apply to jobs, help employers find engineers, and turn market demand plus outcomes into an upskilling plan | Chosen direction |
| Within that: job-seeker side or employer side first? | **Job-seeker side.** I'm the first user. The employer side needs seeker data first. Automated hiring decisions are regulated (NYC LL144, EU AI Act high-risk). Scoring and evidence tracing carry over later. |
| Job discovery, scoring and daily digest (original phase 1) | Postponed. Its job-board adapters get reused. |
| **Cold email and LinkedIn outreach for interviews** | **Current focus.** It's the only channel that has worked for me. It's smaller, needed now, and gives fast feedback. |

### Long-term phases (hiring loop)
1. Discovery, scoring and digest
2. Tailoring and approval
3. Tracker
4. Gap report built from many postings ("Kubernetes in 61% of matches, missing from profile")
5. Learning from outcomes

Auto-submitting applications comes last or never.

### Rules carried over from the hiring loop
- No fully automated mass sending. The agent does the tedious work and a human approves every message.
- No LinkedIn scraping or automation. It's against their terms and risks a ban on an account a job seeker can't afford to lose.
- **No invented experience.** Every claim in a message or resume must trace back to the real profile, enforced by a validator step.
- Keep personal data minimal: store only what's needed, keep each user's data separate, support deletion and opt-out.

## Cold outreach design

### Principles
- **Cheap.** Use APIs and a small model, not Claude computer use, which costs a lot because it screenshots every step.
- **The human sends every message.**
  - Emails: the tool creates **Gmail drafts**. I review, edit and press send.
  - LinkedIn: the tool builds a daily queue (profile link, short connection note, follow-up message). I open each link, paste and send by hand, about 30 seconds each. Free accounts get only a few personalized notes a month, so save them for the best targets.
- **Volume:** about 15 to 30 new emails a day from my personal Gmail.
- **Follow-ups** around day 4 and day 10, also as drafts. Stop as soon as someone replies.
- **Referrals:** download my LinkedIn data export (`Connections.csv`, official, no scraping) and match connections' companies against companies with roles that fit me. Then draft a referral ask that includes the job links.
- **Feedback loop:** log template, recipient role (recruiter, engineering manager, engineer, founder), company and outcome (no reply, reply, referral, interview), so I learn which types of message get replies.

### Where targets come from (recently funded companies)

| Source | What it gives | Cost | Notes |
|---|---|---|---|
| **SEC EDGAR Form D** | Company, amount raised, sale date, year founded, industry, address, **named executive officers and directors** | Free, no key | Filed within 15 days of the first sale. About 35,000 a year (about 140 a business day). US only. Main source. |
| YC directory | Batch, team size, hiring flag, founders, jobs | Free to browse; no official API (third-party scrapers cost about $1 per 1,000 rows) | High quality |
| HN "Who is hiring" (monthly) | Role, stack, often a direct email | Free (Algolia HN API) | Free text, so a small model extracts the fields. Highest intent. |
| Funding news RSS (TechCrunch and similar) | "X raises $12M Series A" | Free | A small model extracts the fields. Covers non-US companies. |
| Crunchbase | Funding rounds | No free API since 2025 | Skip |

**Form D filtering:** drop "Pooled Investment Fund", real estate and banking. Keep technology-related industries, incorporated in the last 1 to 6 years, with a meaningful amount sold. At startups under about 50 people, the officers named in Form D (CEO, CTO) are the hiring managers.

### Matching companies to my resume
1. **Find the website.** Form D has none. A small model guesses domains (`name.com`, `.ai`, `.io`), fetches each homepage, and keeps the one whose page matches the company name.
2. **Look for a job board.** Try the slug on Greenhouse, Lever and Ashby, and score any posted roles against my resume skills.
3. **Rank:**
   - Highest: a posted role that matches my resume.
   - Next: recently funded with no posting (about to hire).
   - Lowest: a posted role that doesn't match.

### Finding people and emails
- **People:** Form D officers, YC founders, and the team or about page. Under about 30 people, write to the founder or CTO. Bigger than that, an engineering manager.
- **Emails, cheapest first:**
  1. Address listed in an HN post or on a team page.
  2. Guess the pattern (`first@domain` is most common at startups, then `first.last@`).
  3. Verify with the Hunter free plan (about 25 searches and 50 verifications a month), spent only on top targets.
  4. Learn from bounces. Spot bounce messages in Gmail, try the next pattern, and record each domain's working pattern.
- **Don't** check addresses by connecting to mail servers yourself (AWS blocks port 25, catch-all servers make it useless, and it hurts reputation).
- **Don't** harvest emails from GitHub commits.

### Pipeline steps
Each step moves records from one `stage` to the next. The workflow runs once a day and is safe to re-run.

```
discover_companies   (form_d | yc | hn_hiring | funding_news)  -> companies: discovered
resolve_domain                                                  -> companies: has_domain
find_openings + match_resume                                    -> companies: scored
find_people                                                     -> contacts: found
find_email           (known | pattern | hunter, with budget)    -> contacts: has_email
pick_daily_targets   (top N per day)                            -> contacts: targeted
draft_message -> verify_claims -> gmail_draft / linkedin_queue
track_replies        (sent, bounced, replied)                   -> feeds back into scoring and email patterns
```

Tables (domain-specific, not a generic JSON store): `companies`, `contacts`, `messages`, `outreach_events`, plus `profiles`. Every user-owned row has a `user_id` from day one, so other users can join later without a rewrite.

Gmail API: needs a Google Cloud project with OAuth. While the app is in "Testing" mode, refresh tokens expire every 7 days. That's fine for me alone, but the app must be published before others can use it.

## Engine changes needed first

Findings from reading the current engine:

1. **Steps pass data through a flat dict with guessed key names.** Executors write `artifacts[f"{node_id}_x"]`, and readers guess the producer's keys (`src/executors/git_commit_executor.py:117` takes a `source_nodes` parameter for this).
   - **Fix:** each executor declares named inputs and outputs. Workflow YAML wires them as `with: { contacts: "{{ find.outputs.contact_ids }}" }`. On import, check that every reference points to a real output.
2. **A failed step doesn't stop the run.** `make_node_func` in `src/engine/orchestrator.py` catches the exception and returns `status: failed`, but plain edges (`add_edge`) still run the next node.
   - **Fix:** a failure routes to END unless the workflow has an explicit `failure` edge.
3. **Settings live on the agent in the database, not on the workflow step.**
   - **Fix:** allow a per-step `with:` override in the YAML.
4. **One run carries one state, but outreach handles many contacts at different stages.**
   - **Design rule:** records live in tables with a `stage` column, and steps pass record IDs, not whole objects. Never keep a workflow paused for days waiting on follow-ups.

Other gaps:
- There's no scheduler anywhere. Use cron or a systemd timer on the EC2 host to call the existing execute endpoint, not an in-process scheduler, which can fire duplicate runs when uvicorn reloads or runs several workers.
- There's no HTTP client in `requirements.txt` (`api_call_executor.py` is a stub).
- There's no in-process LLM client.

Note for later: `evaluate_condition` runs `eval` with empty builtins. That's fine while only I write workflow YAML. It's unsafe once other users can submit YAML.

Rule: make the engine general and keep the data domain-specific. Only generalize something once a second step needs it. Don't let platform work delay sending real emails.

## Build order

1. Engine fix 1 (declared inputs and outputs, checked at import time) and fix 2 (failures stop the run). Fix 1 is mine to write, starting from a short spec.
2. **Form D adapter**, producing `companies` rows with named officers. Mine to write. Before coding, check the exact EDGAR endpoints, the required User-Agent and rate limit, and the Form D XML field names against the current SEC docs.
3. Domain lookup and the email-pattern step (Claude can write these).
4. Drafting: the prompt, the `verify_claims` validator and the message structure (mine), then Gmail drafts (Claude).
5. `track_replies`, follow-ups, then the referral matcher from `Connections.csv`, then the LinkedIn queue.
6. Engine fixes 3 and 4 as soon as a step needs them.

## Open items for the next session
- Collect 2 or 3 past cold emails that got replies, to base the drafting step on.
- Write the spec for engine fix 1.
- Write the spec for the Form D adapter.
- Decide where `profile.md` lives and what format it uses (dealbreakers become hard filters, preferences become weights, plus a skills list).

## Sources
- [Apify: SEC Form D Scraper](https://apify.com/sourcesauce/sec-form-d-funding)
- [Apify: SEC EDGAR Form D Scraper](https://apify.com/logiover/sec-edgar-form-d-scraper?fpr=ewv9tm)
- [DEV: Tracking Form D filings in real time](https://dev.to/michalis_solomou_ef4e3025/how-to-track-sec-form-d-filings-in-real-time-36la)
- [Hunter.io free tier (AgentDeals)](https://agentdeals.dev/vendor/hunter-io)
- [Hunter.io pricing 2026 (LeadHaste)](https://leadhaste.com/blog/hunterio-pricing-2026)
- [Apify: YC Companies & Founders Scraper](https://apify.com/axlymxp/yc-companies-founders-scraper)
- [Crunchbase API review 2026 (ZoomInfo)](https://pipeline.zoominfo.com/sales/crunchbase-api)
- [Crunchbase killed its free API (NextGen Nexus)](https://thenextgennexus.com/2026/05/14/crunchbase-killed-its-free-api-heres-how-to-rebuild-it-2026/)
