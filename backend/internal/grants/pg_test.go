package grants

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/clubins/auth-hack/backend/internal/pgdb"
)

// PgStore satisfies the Store contract.
var _ Store = (*PgStore)(nil)

// TestPgStoreCreateDuplicates pins the duplicate semantics the Store
// contract promises: a taken ID or token wraps ErrNotFound, and the token
// path never echoes the token.
func TestPgStoreCreateDuplicates(t *testing.T) {
	db := pgdb.NewTestDB(t)
	store := NewPgStore(db.Pool)
	ctx := context.Background()

	g := Grant{
		ID:        "g-test-dup",
		VenueID:   "v-001",
		Subject:   "renter-1",
		Token:     "aaaa",
		ExpiresAt: base.Add(MinTTL),
		CreatedAt: base,
	}
	if _, err := store.Create(ctx, g); err != nil {
		t.Fatalf("Create: %v", err)
	}

	t.Run("duplicate id wraps ErrNotFound", func(t *testing.T) {
		dup := g
		dup.Token = "bbbb"
		if _, err := store.Create(ctx, dup); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Create(duplicate id) error = %v, want ErrNotFound", err)
		}
	})

	t.Run("duplicate token wraps ErrNotFound without echoing the token", func(t *testing.T) {
		dup := g
		dup.ID = "g-test-dup-2"
		_, err := store.Create(ctx, dup)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("Create(duplicate token) error = %v, want ErrNotFound", err)
		}
		if strings.Contains(err.Error(), g.Token) {
			t.Fatalf("duplicate-token error echoes the token: %v", err)
		}
	})
}

// TestPgStoreSurvivesRestart is the audit finding's regression test: the
// grant outlives the process. It closes the pool (simulating the restart)
// and reopens a fresh store over the same database.
func TestPgStoreSurvivesRestart(t *testing.T) {
	db := pgdb.NewTestDB(t)
	ctx := context.Background()

	svc := NewService(NewPgStore(db.Pool))
	g, err := svc.Create(ctx, CreateInput{VenueID: "v-001", Subject: "renter-1", TTL: MinTTL}, base)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	db.Pool.Close()

	reopened, err := pgdb.Open(ctx, db.DSN)
	if err != nil {
		t.Fatalf("reopen database: %v", err)
	}
	defer reopened.Close()
	if err := pgdb.Migrate(ctx, reopened); err != nil {
		t.Fatalf("migrate after restart: %v", err)
	}

	got, err := NewService(NewPgStore(reopened)).Resolve(ctx, g.Token, base)
	if err != nil {
		t.Fatalf("Resolve after restart: %v", err)
	}
	if got.ID != g.ID || got.Subject != g.Subject {
		t.Fatalf("grant after restart = %+v, want id %s subject %s", got, g.ID, g.Subject)
	}
}

// TestPgStoreRevokeSemantics pins the Revoke contract against Postgres:
// the first timestamp wins and unknown IDs wrap ErrNotFound.
func TestPgStoreRevokeSemantics(t *testing.T) {
	db := pgdb.NewTestDB(t)
	store := NewPgStore(db.Pool)
	ctx := context.Background()

	g := Grant{
		ID:        "g-test-revoke",
		VenueID:   "v-001",
		Subject:   "renter-1",
		Token:     "cccc",
		ExpiresAt: base.Add(MinTTL),
		CreatedAt: base,
	}
	if _, err := store.Create(ctx, g); err != nil {
		t.Fatalf("Create: %v", err)
	}

	first := base.Add(time.Hour)
	got, err := store.Revoke(ctx, g.ID, first)
	if err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if got.RevokedAt == nil || !got.RevokedAt.Equal(first) {
		t.Fatalf("Revoke stamped %v, want %s", got.RevokedAt, first)
	}

	later := first.Add(time.Hour)
	got2, err := store.Revoke(ctx, g.ID, later)
	if err != nil {
		t.Fatalf("Revoke again: %v", err)
	}
	if !got2.RevokedAt.Equal(first) {
		t.Fatalf("second Revoke stamped %s, want the first %s", got2.RevokedAt, first)
	}

	if _, err := store.Revoke(ctx, "nope", base); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Revoke(unknown) error = %v, want ErrNotFound", err)
	}
}

// TestPgStoreListForVenueScopesByVenue mirrors the in-memory list
// semantics: scoped rows, ordered by ID, unknown venue a non-nil empty
// slice.
func TestPgStoreListForVenueScopesByVenue(t *testing.T) {
	db := pgdb.NewTestDB(t)
	store := NewPgStore(db.Pool)
	ctx := context.Background()

	for _, g := range []Grant{
		{ID: "g-b", VenueID: "v-001", Token: "t-b", ExpiresAt: base.Add(MinTTL), CreatedAt: base, Subject: "r"},
		{ID: "g-a", VenueID: "v-001", Token: "t-a", ExpiresAt: base.Add(MinTTL), CreatedAt: base, Subject: "r"},
		{ID: "g-c", VenueID: "v-002", Token: "t-c", ExpiresAt: base.Add(MinTTL), CreatedAt: base, Subject: "r"},
	} {
		if _, err := store.Create(ctx, g); err != nil {
			t.Fatalf("Create(%s): %v", g.ID, err)
		}
	}

	got, err := store.ListForVenue(ctx, "v-001")
	if err != nil {
		t.Fatalf("ListForVenue: %v", err)
	}
	if len(got) != 2 || got[0].ID != "g-a" || got[1].ID != "g-b" {
		t.Fatalf("ListForVenue(v-001) = %v, want [g-a g-b]", got)
	}

	empty, err := store.ListForVenue(ctx, "v-003")
	if err != nil {
		t.Fatalf("ListForVenue: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("ListForVenue(v-003) = %#v, want non-nil empty slice", empty)
	}
}
