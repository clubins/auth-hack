package pgdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestDB is one throwaway, fully migrated Postgres database for a single
// test. Fresh per test, so behavior tests never see each other's rows.
type TestDB struct {
	// Pool is connected to the created database and already migrated.
	Pool *pgxpool.Pool
	// DSN is the created database's connection string — tests that
	// simulate a restart close Pool and Open a fresh one from DSN.
	DSN string
}

// NewTestDB returns a TestDB, or skips the test when TEST_POSTGRES_DSN is
// unset. The env var points at a postgres:// DSN whose user may create
// databases (the CI service user is a superuser; see
// .github/workflows/backend.yml). CI sets it, so the Postgres-backed
// behavior tests fail loudly when the database is down instead of
// silently passing as skipped; local runs without Postgres skip.
func NewTestDB(tb testing.TB) *TestDB {
	tb.Helper()
	base := os.Getenv("TEST_POSTGRES_DSN")
	if base == "" {
		tb.Skipf("TEST_POSTGRES_DSN is not set; skipping the Postgres-backed store tests")
	}

	ctx := context.Background()
	name, err := randomDBName()
	if err != nil {
		tb.Fatalf("mint test database name: %v", err)
	}

	// The created database needs its own DSN; CREATE DATABASE itself must
	// run on an existing connection, so the admin pool targets the server's
	// postgres database with the same credentials.
	adminDSN, err := withDBName(base, "postgres")
	if err != nil {
		tb.Fatalf("TEST_POSTGRES_DSN: %v", err)
	}
	dbDSN, err := withDBName(base, name)
	if err != nil {
		tb.Fatalf("TEST_POSTGRES_DSN: %v", err)
	}

	admin, err := pgxpool.New(ctx, adminDSN)
	if err != nil {
		tb.Fatalf("connect postgres admin db: %v", err)
	}

	if _, err := admin.Exec(ctx,
		fmt.Sprintf(`CREATE DATABASE %q`, name),
	); err != nil {
		admin.Close()
		tb.Fatalf("create test database %s: %v", name, err)
	}
	tb.Cleanup(func() {
		// WITH (FORCE) drops surviving connections (pg 13+): a leaked
		// pool from a panicked test cannot wedge the cleanup.
		if _, err := admin.Exec(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %q WITH (FORCE)`, name)); err != nil {
			tb.Errorf("drop test database %s: %v", name, err)
		}
		admin.Close()
	})

	pool, err := Open(ctx, dbDSN)
	if err != nil {
		tb.Fatalf("open test database: %v", err)
	}
	if err := Migrate(ctx, pool); err != nil {
		pool.Close()
		tb.Fatalf("migrate test database: %v", err)
	}
	return &TestDB{Pool: pool, DSN: dbDSN}
}

// randomDBName mints a collision-proof database name so concurrent test
// binaries (go test runs package tests in parallel processes) never share
// one database.
func randomDBName() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate test database suffix: %w", err)
	}
	return "authhack_pgtest_" + hex.EncodeToString(b), nil
}

// withDBName returns dsn pointing at dbName. Only the postgres:// URL form
// is supported — the CI and compose wiring uses URLs exclusively.
func withDBName(dsn, dbName string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("parse as URL: %w", err)
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return "", fmt.Errorf("want a postgres:// DSN, got scheme %q", u.Scheme)
	}
	u.Path = "/" + dbName
	return u.String(), nil
}
