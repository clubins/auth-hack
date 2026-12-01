// Postgres-backed stores for the venues domain: PgStore (venues) and
// PgReadingsStore (readings). They implement the same contracts as
// MemStore — identical sentinel errors, ordering, and empty-slice
// semantics — against the API's own Postgres schema (internal/pgdb). The
// seed venues/readings are inserted idempotently (ON CONFLICT DO NOTHING)
// so a restart with a persistent database neither duplicates nor
// overwrites: runtime data in the tables is the database's job now.
package venues

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PgStore persists venues in Postgres. Safe for concurrent use.
type PgStore struct {
	pool *pgxpool.Pool
}

// venueColumns is the column list every venue read selects, in
// scanVenue's order.
const venueColumns = "id, name, address, created_at, updated_at"

// NewPgStore returns a PgStore over pool, seeding seed (nil seeds nothing)
// idempotently: existing rows are left untouched. The pool's database must
// carry the API schema; run pgdb.Migrate before constructing stores.
func NewPgStore(pool *pgxpool.Pool, seed []Venue) (*PgStore, error) {
	s := &PgStore{pool: pool}
	for _, v := range seed {
		if _, err := pool.Exec(context.Background(), `
INSERT INTO venues (id, name, address, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO NOTHING`,
			v.ID, v.Name, v.Address, v.CreatedAt, v.UpdatedAt); err != nil {
			return nil, fmt.Errorf("seed venue %s: %w", v.ID, err)
		}
	}
	return s, nil
}

// List returns every venue ordered by ID.
func (s *PgStore) List(ctx context.Context) ([]Venue, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+venueColumns+` FROM venues ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list venues: %w", err)
	}
	defer rows.Close()

	out := []Venue{}
	for rows.Next() {
		v, err := scanVenue(rows)
		if err != nil {
			return nil, fmt.Errorf("scan venue: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list venues: %w", err)
	}
	return out, nil
}

// Get returns one venue or an error wrapping ErrNotFound.
func (s *PgStore) Get(ctx context.Context, id string) (Venue, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT `+venueColumns+` FROM venues WHERE id = $1`, id)
	v, err := scanVenue(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Venue{}, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return Venue{}, fmt.Errorf("get venue: %w", err)
	}
	return v, nil
}

// scanVenue scans one venue row, timestamps normalized to UTC (see
// grants.scanGrant for why).
func scanVenue(row interface{ Scan(dest ...any) error }) (Venue, error) {
	var v Venue
	var createdAt, updatedAt time.Time
	if err := row.Scan(&v.ID, &v.Name, &v.Address, &createdAt, &updatedAt); err != nil {
		return Venue{}, err
	}
	v.CreatedAt, v.UpdatedAt = createdAt.UTC(), updatedAt.UTC()
	return v, nil
}

// PgReadingsStore persists readings in Postgres. Safe for concurrent use.
type PgReadingsStore struct {
	pool *pgxpool.Pool
}

// NewPgReadingsStore returns a PgReadingsStore over pool, seeding seed
// (nil seeds nothing) idempotently.
func NewPgReadingsStore(pool *pgxpool.Pool, seed []Reading) (*PgReadingsStore, error) {
	s := &PgReadingsStore{pool: pool}
	for _, r := range seed {
		if _, err := pool.Exec(context.Background(), `
INSERT INTO readings (id, venue_id, measured_at, temperature_c)
VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO NOTHING`,
			r.ID, r.VenueID, r.MeasuredAt, r.TemperatureC); err != nil {
			return nil, fmt.Errorf("seed reading %s: %w", r.ID, err)
		}
	}
	return s, nil
}

// ListForVenue returns the venue's readings ordered oldest first, ID
// breaking ties. Unknown venues list as empty — whether a venue exists is
// the venues Store's question, not the readings store's.
func (s *PgReadingsStore) ListForVenue(ctx context.Context, venueID string) ([]Reading, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id, measured_at, temperature_c
FROM readings
WHERE venue_id = $1
ORDER BY measured_at, id`, venueID)
	if err != nil {
		return nil, fmt.Errorf("list readings for venue: %w", err)
	}
	defer rows.Close()

	out := []Reading{}
	for rows.Next() {
		var r Reading
		var measuredAt time.Time
		if err := rows.Scan(&r.ID, &measuredAt, &r.TemperatureC); err != nil {
			return nil, fmt.Errorf("scan reading: %w", err)
		}
		r.VenueID, r.MeasuredAt = venueID, measuredAt.UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list readings for venue: %w", err)
	}
	return out, nil
}
