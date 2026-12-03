# Measurements

BUILD_GUIDE step 15. Each number decides a later optimization; collect them
once, keep them in the PR, and re-run when the code they measure changes.

The database benchmarks create and drop their own schema, and refuse to run
without `BENCH_DATABASE_URL` pointing at a disposable Postgres (the test
one works):

```bash
docker run -d --name orch-test-pg -e POSTGRES_PASSWORD=pg -p 5434:5432 postgres:16
export BENCH_DATABASE_URL='postgres://postgres:pg@localhost:5434/postgres?sslmode=disable'
```

| What | Command |
|---|---|
| Auth: req/s for `GET /experiments` with 1 vs 10k API keys | `go run ./bench/auth -duration 10s -concurrency 16` |
| Leases: claims/s and claim latency, R runners x C slots | `go run ./bench/leases -runners 4 -capacity 50 -trials 5000 -work 50ms` |
| Gateway: added latency per proxied call | `go run ./bench/gateway -requests 5000 -concurrency 16` |
| Trial startup: leased -> running -> first output | the SQL below, over real trials |

Every trial records a `timings` note event: `leased_to_running_ms`,
`stage_ms` (task files and repo checkout), `first_output_ms` (container
start, including an image pull when the image isn't local, until the agent
prints its first line) and `agent_ms`.

```sql
SELECT count(*) AS trials,
  percentile_cont(0.5) WITHIN GROUP (ORDER BY (data->>'leased_to_running_ms')::int) AS leased_to_running_p50,
  percentile_cont(0.5) WITHIN GROUP (ORDER BY (data->>'stage_ms')::int) AS stage_p50,
  percentile_cont(0.5) WITHIN GROUP (ORDER BY (data->>'first_output_ms')::int) AS first_output_p50,
  percentile_cont(0.9) WITHIN GROUP (ORDER BY (data->>'first_output_ms')::int) AS first_output_p90,
  percentile_cont(0.5) WITHIN GROUP (ORDER BY (data->>'agent_ms')::int) AS agent_p50
FROM trial_events WHERE kind = 'note' AND data->>'note' = 'timings';
```

## First numbers (2026-12-03)

One Apple Silicon laptop, Docker Desktop, Postgres 16 in Docker, everything
on the same machine. A baseline to compare against, not a capacity claim.

| Measurement | Result |
|---|---|
| Auth, 16 clients | 1 key: 5711 req/s, p99 5.5ms. 10,001 keys: 5561 req/s, p99 5.5ms. Unchanged, as it should be: the lookup is one unique-index read by prefix. |
| Leases, 4 runners x 50 slots, 5000 trials, 50ms work, 1 tenant | 1572 trials/s; 41 claims/s at 37.9 trials per claim; claim p50 5.1ms, p90 10.0ms, p99 15.1ms. |
| Gateway overhead, 16 clients, 8 KB prompt, in-memory resolver | p50 0.92ms, p99 1.72ms (target: p99 under 10ms). |
| Trial startup, 17 hello trials | leased -> running 8ms, staging 1ms, container start to first output 756ms p50 / 1049ms p90 (amd64 image under emulation), agent 964ms. |

What they say so far:

- Container start is the whole of trial startup; staging and the queue are
  noise next to it. That points at warm sandboxes (a pool of started
  containers) before anything in the scheduler, and at measuring this again
  on a Linux host with a native-architecture image.
- Claims lock every tenant with queued work, so claims for one tenant take
  turns. At 41 claims/s with p99 15ms that isn't the limit yet; re-run with
  more runners and `-tenants 20` to find where it becomes one.
- The gateway's own overhead is small; with the database resolver each call
  adds an indexed key lookup and two small writes, which the next run of
  this benchmark against Postgres should measure.
