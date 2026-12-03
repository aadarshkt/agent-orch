// Package dbtest gives each test its own freshly migrated Postgres schema.
//
// Tests that need it skip unless TEST_DATABASE_URL points at a disposable
// database, e.g.
//
//	docker run -d --name orch-test-pg -e POSTGRES_PASSWORD=pg -p 5434:5432 postgres:16
//	export TEST_DATABASE_URL='postgres://postgres:pg@localhost:5434/postgres?sslmode=disable'
//
// Each test gets a schema of its own (dropped afterwards), so test packages
// can run in parallel against the same database.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
)

// Fresh returns a pool on an empty, migrated schema, or skips the test when
// TEST_DATABASE_URL is unset.
func Fresh(t testing.TB) *pgxpool.Pool {
	t.Helper()
	return FreshWith(t, nil)
}

// FreshWith is Fresh with the pool's configuration adjusted first (e.g.
// tenancy.ConfigureRLS). A second pool on the same schema comes from
// OpenAgain.
func FreshWith(t testing.TB, configure func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL not set (see internal/db/dbtest)")
	}
	ctx := context.Background()

	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	schema := "test_" + hex.EncodeToString(suffix)

	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("TEST_DATABASE_URL: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		admin.Close(ctx)
	})

	scoped, err := withSearchPath(base, schema)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, scoped); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pool, err := db.OpenWith(ctx, scoped, configure)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	urls.Store(pool, scoped)
	return pool
}

var urls sync.Map // *pgxpool.Pool -> its schema-scoped URL

// OpenAgain opens another pool on the schema of a pool from Fresh, with its
// own configuration.
func OpenAgain(t testing.TB, pool *pgxpool.Pool, configure func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	url, ok := urls.Load(pool)
	if !ok {
		t.Fatal("OpenAgain needs a pool from dbtest.Fresh")
	}
	other, err := db.OpenWith(context.Background(), url.(string), configure)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	return other
}

// withSearchPath adds search_path to a postgres:// URL; pgx sends unknown
// URL parameters to the server as session settings.
func withSearchPath(raw, schema string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String(), nil
}
