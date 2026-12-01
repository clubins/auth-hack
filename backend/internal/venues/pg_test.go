package venues

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/clubins/auth-hack/backend/internal/pgdb"
)

// PgStore and PgReadingsStore satisfy the store contracts.
var (
	_ Store         = (*PgStore)(nil)
	_ ReadingsStore = (*PgReadingsStore)(nil)
)

// TestPgStoreGet mirrors the in-memory Get semantics: every seed venue
// round-trips exactly (via the same JSON normalization the client sees)
// and an unknown ID wraps ErrNotFound.
func TestPgStoreGet(t *testing.T) {
	db := pgdb.NewTestDB(t)
	store, err := NewPgStore(db.Pool, DefaultSeed())
	if err != nil {
		t.Fatalf("NewPgStore: %v", err)
	}
	ctx := context.Background()

	for _, want := range DefaultSeed() {
		t.Run(want.ID, func(t *testing.T) {
			got, err := store.Get(ctx, want.ID)
			if err != nil {
				t.Fatalf("Get(%q): %v", want.ID, err)
			}
			if !reflect.DeepEqual(normalize(t, got), normalize(t, want)) {
				t.Fatalf("Get(%q) = %+v, want %+v", want.ID, got, want)
			}
		})
	}

	if _, err := store.Get(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(unknown) error = %v, want ErrNotFound", err)
	}
}

// TestPgStoreList mirrors the in-memory List semantics: the full seed
// ordered by ID, and an unseeded store lists as a non-nil empty slice.
func TestPgStoreList(t *testing.T) {
	t.Run("returns seed sorted by id", func(t *testing.T) {
		db := pgdb.NewTestDB(t)
		store, err := NewPgStore(db.Pool, DefaultSeed())
		if err != nil {
			t.Fatalf("NewPgStore: %v", err)
		}

		got, err := store.List(context.Background())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != len(DefaultSeed()) {
			t.Fatalf("List returned %d venues, want %d", len(got), len(DefaultSeed()))
		}
		for i := 1; i < len(got); i++ {
			if got[i-1].ID >= got[i].ID {
				t.Fatalf("List not sorted by id: %q before %q", got[i-1].ID, got[i].ID)
			}
		}
		if !reflect.DeepEqual(normalize(t, got), normalize(t, DefaultSeed())) {
			t.Fatalf("List = %+v, want seed", got)
		}
	})

	t.Run("empty store lists as empty slice", func(t *testing.T) {
		db := pgdb.NewTestDB(t)
		store, err := NewPgStore(db.Pool, nil)
		if err != nil {
			t.Fatalf("NewPgStore: %v", err)
		}

		got, err := store.List(context.Background())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("List = %#v, want non-nil empty slice", got)
		}
	})

	t.Run("seeding twice does not duplicate or overwrite", func(t *testing.T) {
		db := pgdb.NewTestDB(t)
		seed := []Venue{{ID: "v-x", Name: "before", Address: "a", CreatedAt: time.Now(), UpdatedAt: time.Now()}}
		if _, err := NewPgStore(db.Pool, seed); err != nil {
			t.Fatalf("first NewPgStore: %v", err)
		}
		// A second boot with a changed seed row must leave the stored
		// venue untouched: the database owns the data after the first seed.
		seed[0].Name = "after"
		if _, err := NewPgStore(db.Pool, seed); err != nil {
			t.Fatalf("second NewPgStore: %v", err)
		}

		store, err := NewPgStore(db.Pool, nil)
		if err != nil {
			t.Fatalf("third NewPgStore: %v", err)
		}
		got, err := store.Get(context.Background(), "v-x")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Name != "before" {
			t.Fatalf("reseed overwrote the venue: name = %q, want %q", got.Name, "before")
		}
	})
}

// TestPgReadingsStoreListForVenue mirrors the in-memory readings
// semantics: oldest first with ID tie-breaking, unknown venue a non-nil
// empty slice.
func TestPgReadingsStoreListForVenue(t *testing.T) {
	db := pgdb.NewTestDB(t)
	store, err := NewPgReadingsStore(db.Pool, DefaultReadingsSeed())
	if err != nil {
		t.Fatalf("NewPgReadingsStore: %v", err)
	}
	ctx := context.Background()

	for _, venueID := range []string{"v-001", "v-002", "v-003"} {
		t.Run(venueID, func(t *testing.T) {
			got, err := store.ListForVenue(ctx, venueID)
			if err != nil {
				t.Fatalf("ListForVenue(%q): %v", venueID, err)
			}
			if want := seedVenueReadings(venueID); !reflect.DeepEqual(normalize(t, got), normalize(t, want)) {
				t.Fatalf("ListForVenue(%q) = %+v, want %+v", venueID, got, want)
			}
			for i := 1; i < len(got); i++ {
				if !got[i-1].MeasuredAt.Before(got[i].MeasuredAt) {
					t.Fatalf("readings not oldest first: %v before %v", got[i-1].MeasuredAt, got[i].MeasuredAt)
				}
			}
		})
	}

	t.Run("unknown venue lists as empty slice", func(t *testing.T) {
		got, err := store.ListForVenue(ctx, "nope")
		if err != nil {
			t.Fatalf("ListForVenue: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("ListForVenue(unknown) = %#v, want non-nil empty slice", got)
		}
	})
}

// TestPgReadingsStoreOrdersByMeasuredAt mirrors the in-memory ordering
// contract, including the ID tie-break on equal instants.
func TestPgReadingsStoreOrdersByMeasuredAt(t *testing.T) {
	db := pgdb.NewTestDB(t)
	ten := time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC)
	store, err := NewPgReadingsStore(db.Pool, []Reading{
		{ID: "r-late", VenueID: "v-001", MeasuredAt: ten.Add(time.Hour)},
		{ID: "r-early-b", VenueID: "v-001", MeasuredAt: ten},
		{ID: "r-early-a", VenueID: "v-001", MeasuredAt: ten},
		{ID: "r-other", VenueID: "v-002", MeasuredAt: ten},
	})
	if err != nil {
		t.Fatalf("NewPgReadingsStore: %v", err)
	}

	got, err := store.ListForVenue(context.Background(), "v-001")
	if err != nil {
		t.Fatalf("ListForVenue: %v", err)
	}
	want := []string{"r-early-a", "r-early-b", "r-late"}
	if len(got) != len(want) {
		t.Fatalf("listed %d readings, want %d", len(got), len(want))
	}
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("position %d = %q, want %q", i, got[i].ID, id)
		}
	}
}
