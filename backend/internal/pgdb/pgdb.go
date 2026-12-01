// Package pgdb owns the backend's Postgres access: connection pooling and
// the API's own schema area. The schema is applied from embedded, ordered
// SQL migrations and tracked in a schema_migrations table, so a boot is
// idempotent and auditable.
//
// Ownership boundary (deliberate): this schema lives in its own database,
// entirely separate from Logto's PostgreSQL. The API never touches Logto's
// tables, and Logto never touches these — the two share no credentials.
package pgdb

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// migrationsFS embeds the ordered migration files. File names must sort in
// application order: the zero-padded numeric prefix (0001_, 0002_, …)
// guarantees that with a plain lexical sort.
//
//go:embed migrations/*.sql
var migrationsFS embed.FS

// migrationsDir is the embedded directory migrationsFS is read from.
const migrationsDir = "migrations"

// Open returns a connection pool for the DSN or an error. The pool is
// pinged before it is returned, so a broken database fails the boot loudly
// instead of failing every request later.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return pool, nil
}

// Migrate applies every embedded migration that schema_migrations does not
// record yet, newest-first is never a concern: files apply in name order,
// each in its own transaction together with its bookkeeping row. Applying
// an already-applied set is a no-op, so boots and tests are idempotent.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	entries, err := fs.ReadDir(migrationsFS, migrationsDir)
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		if err := applyMigration(ctx, pool, name); err != nil {
			return err
		}
	}
	return nil
}

// applyMigration applies one migration file in a transaction, unless its
// version is already recorded.
func applyMigration(ctx context.Context, pool *pgxpool.Pool, name string) error {
	sql, err := migrationsFS.ReadFile(migrationsDir + "/" + name)
	if err != nil {
		return fmt.Errorf("read migration %s: %w", name, err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin migration %s: %w", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op once Commit succeeds

	// The bookkeeping table is created lazily inside the first
	// transaction so the whole mechanism ships with the schema itself.
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
	version    text PRIMARY KEY,
	applied_at timestamptz NOT NULL DEFAULT now()
)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	var applied bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, name,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check migration %s: %w", name, err)
	}
	if applied {
		return nil
	}

	if _, err := tx.Exec(ctx, string(sql)); err != nil {
		return fmt.Errorf("apply migration %s: %w", name, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO schema_migrations (version) VALUES ($1)`, name,
	); err != nil {
		return fmt.Errorf("record migration %s: %w", name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit migration %s: %w", name, err)
	}
	return nil
}
