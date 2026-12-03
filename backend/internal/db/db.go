// Package db is the Postgres schema, its migrations, and the connection pool.
//
// Control-plane metadata lives here. Every tenant-owned row carries
// tenant_id; queries must always filter on it (the API does it through the
// Principal), and Postgres row-level security is the second wall behind that
// (BUILD_GUIDE step 13).
//
// High-volume trace data (trial_events, llm_calls) is written through
// internal/telemetry, never row by row from request handlers, so it can move
// to a columnar store later without touching callers.
//
// Queries are plain SQL through pgx. A row scans into its struct with
//
//	rows, err := q.Query(ctx, `SELECT * FROM trials WHERE id = $1`, id)
//	trials, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.Trial])
package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver "pgx", for goose
	"github.com/pressly/goose/v3"
)

// DBTX is what a query needs. A *pgxpool.Pool, a pgx.Tx and a *pgx.Conn all
// satisfy it, so the same function runs inside or outside a transaction.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// DefaultURL is the dev database dev.sh runs in Docker.
const DefaultURL = "postgres://postgres:postgres@localhost:5433/postgres?sslmode=disable"

// URL is DATABASE_URL, or DefaultURL when it's unset.
func URL() string {
	if url := os.Getenv("DATABASE_URL"); url != "" {
		return url
	}
	return DefaultURL
}

// Open connects a pool and checks the database answers.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	return OpenWith(ctx, url, nil)
}

// OpenWith is Open with a chance to adjust the pool's configuration (hooks,
// sizes) first.
func OpenWith(ctx context.Context, url string, configure func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL: %w", err)
	}
	if configure != nil {
		configure(cfg)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database at %s: %w", redact(url), err)
	}
	return pool, nil
}

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrate brings the schema to the latest migration.
func Migrate(ctx context.Context, url string) error {
	sqlDB, err := sql.Open("pgx", url)
	if err != nil {
		return err
	}
	defer sqlDB.Close()

	var legacy bool
	err = sqlDB.QueryRowContext(ctx, `SELECT to_regclass('alembic_version') IS NOT NULL`).Scan(&legacy)
	if err != nil {
		return fmt.Errorf("database at %s: %w", redact(url), err)
	}
	if legacy {
		return errors.New("this database still has the old Python (Alembic) schema; " +
			"it holds no data worth keeping, so reset it: `docker rm -f agent-orch-postgres` " +
			"for the dev database, then run dev.sh again")
	}

	migrations, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations)
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}

// redact hides the password in a connection URL for error messages.
func redact(url string) string {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return "(unparseable DATABASE_URL)"
	}
	return fmt.Sprintf("%s:%d/%s", cfg.Host, cfg.Port, cfg.Database)
}
