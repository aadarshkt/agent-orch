// Command leases measures the trial queue: R simulated runners with C slots
// each work through N queued trials, claiming, "running" each for a while,
// and completing (BUILD_GUIDE step 15). It reports claims/second, trials
// per second, and claim latency. Watch the database while it runs
// (`docker stats` on its container) to see where the first bottleneck is.
//
//	BENCH_DATABASE_URL=... go run ./bench/leases -runners 4 -capacity 50 -trials 5000 -work 50ms
//
// Each runner has its own connection pool, as separate processes would.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/bench/benchdb"
	"github.com/aadarshkt/agent-orch/backend/internal/runner"
)

func main() {
	runners := flag.Int("runners", 4, "simulated runner processes")
	capacity := flag.Int("capacity", 50, "trial slots per runner")
	trials := flag.Int("trials", 5000, "queued trials")
	tenants := flag.Int("tenants", 1, "tenants the trials are spread over")
	work := flag.Duration("work", 50*time.Millisecond, "how long each trial \"runs\"")
	poll := flag.Duration("poll", 100*time.Millisecond, "how often a runner with free slots claims")
	flag.Parse()
	if err := run(*runners, *capacity, *trials, *tenants, *work, *poll); err != nil {
		fmt.Fprintln(os.Stderr, "bench/leases:", err)
		os.Exit(1)
	}
}

func run(runners, capacity, trials, tenants int, work, poll time.Duration) error {
	ctx := context.Background()
	schema, err := benchdb.New(ctx)
	if err != nil {
		return err
	}
	defer schema.Drop()
	setup, err := schema.Open(ctx, 4, nil)
	if err != nil {
		return err
	}
	defer setup.Close()
	if err := queue(ctx, setup, trials, tenants, runners*capacity); err != nil {
		return err
	}
	fmt.Printf("%d runners x %d slots, %d trials over %d tenant(s), %s of work each\n",
		runners, capacity, trials, tenants, work)

	var claims, claimed, completed atomic.Int64
	var mu sync.Mutex
	var latencies []time.Duration
	start := time.Now()
	var wg sync.WaitGroup
	for r := range runners {
		pool, err := schema.Open(ctx, 8, nil)
		if err != nil {
			return err
		}
		defer pool.Close()
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprintf("bench-runner-%d", r)
			var inflight atomic.Int64
			var trialsWG sync.WaitGroup
			for completed.Load() < int64(trials) {
				free := capacity - int(inflight.Load())
				if free > 0 {
					var got []uuid.UUID
					t0 := time.Now()
					err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
						rows, err := runner.Claim(ctx, tx, id, free, time.Now(), runner.LeaseDuration)
						for _, t := range rows {
							got = append(got, t.ID)
						}
						return err
					})
					lat := time.Since(t0)
					if err != nil {
						fmt.Fprintln(os.Stderr, "claim:", err)
						return
					}
					claims.Add(1)
					mu.Lock()
					latencies = append(latencies, lat)
					mu.Unlock()
					claimed.Add(int64(len(got)))
					for _, trialID := range got {
						inflight.Add(1)
						trialsWG.Add(1)
						go func() {
							defer trialsWG.Done()
							defer inflight.Add(-1)
							time.Sleep(work)
							ok, err := runner.Complete(ctx, pool, id, trialID, runner.Outcome{Status: "succeeded"}, time.Now())
							if err != nil || !ok {
								fmt.Fprintln(os.Stderr, "complete:", ok, err)
							}
							completed.Add(1)
						}()
					}
					if len(got) == free {
						continue // more may be waiting: claim again right away
					}
				}
				time.Sleep(poll)
			}
			trialsWG.Wait()
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	p50, p90, p99 := benchdb.Percentiles(latencies)
	fmt.Printf("  finished %d trials in %s: %.0f trials/s\n", completed.Load(), elapsed.Round(time.Millisecond),
		float64(completed.Load())/elapsed.Seconds())
	fmt.Printf("  %d claims (%.0f claims/s), %.1f trials per claim\n", claims.Load(),
		float64(claims.Load())/elapsed.Seconds(), float64(claimed.Load())/float64(max(1, claims.Load())))
	fmt.Printf("  claim latency p50 %s  p90 %s  p99 %s\n", benchdb.Fmt(p50), benchdb.Fmt(p90), benchdb.Fmt(p99))
	return nil
}

// queue creates the tenants and trials. Each tenant may run every slot, so
// the cap doesn't throttle the measurement.
func queue(ctx context.Context, pool *pgxpool.Pool, trials, tenants, slots int) error {
	for i := range tenants {
		var tenantID, taskSetID, taskID, expID uuid.UUID
		err := pool.QueryRow(ctx, `INSERT INTO tenants (slug, name, max_concurrent_trials) VALUES ($1, $1, $2) RETURNING id`,
			fmt.Sprintf("t%d", i), slots).Scan(&tenantID)
		if err == nil {
			err = pool.QueryRow(ctx, `INSERT INTO task_sets (tenant_id, name, version) VALUES ($1, 'ts', 'v') RETURNING id`, tenantID).Scan(&taskSetID)
		}
		if err == nil {
			err = pool.QueryRow(ctx, `INSERT INTO tasks (tenant_id, task_set_id, external_id, spec, spec_hash) VALUES ($1, $2, 't', '{}', 'h') RETURNING id`, tenantID, taskSetID).Scan(&taskID)
		}
		if err == nil {
			err = pool.QueryRow(ctx, `INSERT INTO experiments (tenant_id, name, spec, spec_hash, task_set_id) VALUES ($1, 'e', '{}', 'h', $2) RETURNING id`, tenantID, taskSetID).Scan(&expID)
		}
		if err == nil {
			n := trials / tenants
			if i < trials%tenants {
				n++
			}
			_, err = pool.Exec(ctx, `INSERT INTO trials (tenant_id, experiment_id, task_id, agent_name, runtime_name, model, fingerprint, plan, seed, queued_at)
				SELECT $1, $2, $3, 'a', 'r', 'm', 'f', '{}', g, now() + g * interval '1 microsecond' FROM generate_series(1, $4) g`,
				tenantID, expID, taskID, n)
		}
		if err != nil {
			return err
		}
	}
	_, err := pool.Exec(ctx, `ANALYZE trials`)
	return err
}
