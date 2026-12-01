// PgStore is the Postgres-backed Store for grants: the persistence half of
// the audit fix for "restart drops grants". It implements the same Store
// contract as MemStore — identical sentinel errors, identical ordering and
// revocation semantics — against the API's own Postgres schema
// (internal/pgdb). The error messages keep the MemStore guarantee that no
// token is ever echoed.
package grants

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PgStore persists grants in Postgres. Safe for concurrent use — pgxpool
// serializes access per connection.
type PgStore struct {
	pool *pgxpool.Pool
}

// NewPgStore returns a PgStore over pool. The pool's database must carry
// the API schema; run pgdb.Migrate before constructing stores.
func NewPgStore(pool *pgxpool.Pool) *PgStore {
	return &PgStore{pool: pool}
}

// grantColumns is the column list every grant read selects, in scanGrant's
// order.
const grantColumns = "id, venue_id, subject, token, expires_at, created_at, revoked_at"

// uniqueViolationCode is PostgreSQL's SQLSTATE class for constraint
// violations on INSERT/UPDATE.
const uniqueViolationCode = "23505"

// Create stores g or an error wrapping ErrNotFound when the ID or token is
// already taken — the database's unique constraints enforce what MemStore's
// maps enforce.
func (s *PgStore) Create(ctx context.Context, g Grant) (Grant, error) {
	row := s.pool.QueryRow(ctx, `
INSERT INTO grants (id, venue_id, subject, token, expires_at, created_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING `+grantColumns,
		g.ID, g.VenueID, g.Subject, g.Token, g.ExpiresAt, g.CreatedAt)
	out, err := scanGrant(row)
	if err != nil {
		if uniqueViolation(err) {
			var pgErr *pgconn.PgError
			errors.As(err, &pgErr)
			if pgErr.ConstraintName == "grants_token_key" {
				// Deliberately name no token in the message: errors from
				// here can reach the request log, and tokens must not.
				return Grant{}, fmt.Errorf("%w: token already issued", ErrNotFound)
			}
			return Grant{}, fmt.Errorf("%w: id %s", ErrNotFound, g.ID)
		}
		return Grant{}, fmt.Errorf("create grant: %w", err)
	}
	return out, nil
}

// Get returns one grant by ID or an error wrapping ErrNotFound.
func (s *PgStore) Get(ctx context.Context, id string) (Grant, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT `+grantColumns+` FROM grants WHERE id = $1`, id)
	g, err := scanGrant(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Grant{}, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return Grant{}, fmt.Errorf("get grant: %w", err)
	}
	return g, nil
}

// GetByToken returns one grant by token or an error wrapping ErrNotFound.
// The error message never echoes the token.
func (s *PgStore) GetByToken(ctx context.Context, token string) (Grant, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT `+grantColumns+` FROM grants WHERE token = $1`, token)
	g, err := scanGrant(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Grant{}, fmt.Errorf("%w: token rejected", ErrNotFound)
		}
		return Grant{}, fmt.Errorf("get grant by token: %w", err)
	}
	return g, nil
}

// ListForVenue returns every grant for the venue ordered by ID.
func (s *PgStore) ListForVenue(ctx context.Context, venueID string) ([]Grant, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+grantColumns+` FROM grants WHERE venue_id = $1 ORDER BY id`, venueID)
	if err != nil {
		return nil, fmt.Errorf("list grants for venue: %w", err)
	}
	defer rows.Close()

	out := []Grant{}
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, fmt.Errorf("scan grant: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list grants for venue: %w", err)
	}
	return out, nil
}

// Revoke stamps revokedAt on the grant with the given ID. Revoking an
// already-revoked grant keeps the first timestamp (COALESCE does what
// MemStore's nil check does). Unknown IDs wrap ErrNotFound.
func (s *PgStore) Revoke(ctx context.Context, id string, revokedAt time.Time) (Grant, error) {
	row := s.pool.QueryRow(ctx, `
UPDATE grants
SET revoked_at = COALESCE(revoked_at, $2)
WHERE id = $1
RETURNING `+grantColumns,
		id, revokedAt)
	g, err := scanGrant(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Grant{}, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return Grant{}, fmt.Errorf("revoke grant: %w", err)
	}
	return g, nil
}

// scanGrant scans one grant row. Scanned timestamps are normalized to UTC:
// a timestamptz is a UTC instant, and the wire format (and MemStore
// behavior) reads best as a stable RFC3339 Z-suffixed string. Every scan
// allocates fresh values, so a returned grant can never alias another.
func scanGrant(row interface{ Scan(dest ...any) error }) (Grant, error) {
	var g Grant
	var expiresAt, createdAt time.Time
	var revokedAt *time.Time
	if err := row.Scan(&g.ID, &g.VenueID, &g.Subject, &g.Token,
		&expiresAt, &createdAt, &revokedAt); err != nil {
		return Grant{}, err
	}
	g.ExpiresAt, g.CreatedAt = expiresAt.UTC(), createdAt.UTC()
	if revokedAt != nil {
		utc := revokedAt.UTC()
		g.RevokedAt = &utc
	}
	return g, nil
}

// uniqueViolation reports whether err is PostgreSQL's unique-constraint
// violation.
func uniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolationCode
}
