-- 0001_grants_venues_readings.sql — the API's initial schema.
--
-- Everything here belongs to the Go API's own stores (venues, readings,
-- renter grants). It is a separate database from Logto's PostgreSQL: the
-- API never touches Logto's tables, and Logto never touches these.
--
-- Text primary keys mirror the domain identifiers the Go stores mint
-- (g-…/r-…, seed venue ids v-…). Timestamps are timestamptz and hold UTC
-- instants; a grant's RevokedAt is NULLable because NULL means "active".

CREATE TABLE grants (
    id         text PRIMARY KEY,
    venue_id   text NOT NULL,
    subject    text NOT NULL,
    -- Unique: token lookup is the hot path for grant use, and uniqueness
    -- is what makes "token already issued" a database guarantee rather
    -- than an application promise.
    token      text NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL,
    revoked_at timestamptz
);

CREATE TABLE venues (
    id         text PRIMARY KEY,
    name       text NOT NULL,
    address    text NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);

CREATE TABLE readings (
    id            text PRIMARY KEY,
    venue_id      text NOT NULL,
    measured_at   timestamptz NOT NULL,
    temperature_c double precision NOT NULL
);

-- Per-venue time-series reads order by (measured_at, id).
CREATE INDEX readings_venue_measured_idx ON readings (venue_id, measured_at);
