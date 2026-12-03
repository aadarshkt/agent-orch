// Package benchdb gives a benchmark its own migrated schema in a disposable
// database, dropped when it finishes.
package benchdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
)

// URL is BENCH_DATABASE_URL. Benchmarks never fall back to DATABASE_URL:
// they create and drop schemas, which has no place in a real database.
func URL() (string, error) {
	u := os.Getenv("BENCH_DATABASE_URL")
	if u == "" {
		return "", errors.New("set BENCH_DATABASE_URL to a disposable Postgres, e.g. " +
			"postgres://postgres:pg@localhost:5434/postgres?sslmode=disable")
	}
	return u, nil
}

// Schema is a fresh migrated schema; Drop removes it.
type Schema struct {
	URL  string
	name string
	base string
}

func New(ctx context.Context) (*Schema, error) {
	base, err := URL()
	if err != nil {
		return nil, err
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	name := "bench_" + hex.EncodeToString(suffix)
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		return nil, err
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	s := &Schema{URL: u.String(), name: name, base: base}
	if err := db.Migrate(ctx, s.URL); err != nil {
		s.Drop()
		return nil, err
	}
	return s, nil
}

// Open is a pool on the schema, configured like the service it stands for.
func (s *Schema) Open(ctx context.Context, maxConns int32, configure func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	return db.OpenWith(ctx, s.URL, func(cfg *pgxpool.Config) {
		if maxConns > 0 {
			cfg.MaxConns = maxConns
		}
		if configure != nil {
			configure(cfg)
		}
	})
}

func (s *Schema) Drop() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if conn, err := pgx.Connect(ctx, s.base); err == nil {
		_, _ = conn.Exec(ctx, "DROP SCHEMA "+s.name+" CASCADE")
		conn.Close(ctx)
	}
}

// Percentiles returns p50, p90 and p99 of the samples.
func Percentiles(samples []time.Duration) (p50, p90, p99 time.Duration) {
	if len(samples) == 0 {
		return
	}
	sorted := append([]time.Duration(nil), samples...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	at := func(p float64) time.Duration { return sorted[min(len(sorted)-1, int(p*float64(len(sorted))))] }
	return at(0.50), at(0.90), at(0.99)
}

// Fmt prints a duration in milliseconds with two decimals.
func Fmt(d time.Duration) string { return fmt.Sprintf("%.2fms", float64(d.Microseconds())/1000) }
