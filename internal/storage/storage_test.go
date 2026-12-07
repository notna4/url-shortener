package storage

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"testing"
)

func newTestStorage(t *testing.T) (*Storage, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := New(dbPath)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})
	return store, dbPath
}

func TestGenerateCode(t *testing.T) {
	validChars := regexp.MustCompile(`^[a-zA-Z0-9]{7}$`)
	for i := 0; i < 20; i++ {
		code, err := GenerateCode(7)
		if err != nil {
			t.Fatalf("GenerateCode: %v", err)
		}
		if !validChars.MatchString(code) {
			t.Fatalf("generated invalid code %q", code)
		}
	}
}

func TestCreateListStatsDeleteAndReset(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStorage(t)

	// Empty list returns empty non-nil slice.
	empty, err := store.ListLinks(ctx)
	if err != nil {
		t.Fatalf("ListLinks: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("expected 0 links, got %d", len(empty))
	}

	// Create auto-generated link.
	first, err := store.CreateLink("https://go.dev", "")
	if err != nil {
		t.Fatalf("CreateLink auto: %v", err)
	}
	if first.ID != 1 || len(first.Code) != 7 || first.Visits != 0 || first.LastVisitAt != nil {
		t.Fatalf("unexpected first link: %+v", first)
	}

	// Create custom link and verify duplicate returns ErrConflict.
	second, err := store.CreateLink("https://example.com", "custom1")
	if err != nil {
		t.Fatalf("CreateLink custom: %v", err)
	}
	if second.ID != 2 || second.Code != "custom1" {
		t.Fatalf("unexpected second link: %+v", second)
	}
	if _, err := store.CreateLink("https://example.org", "custom1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}

	// Stats before visit: visits=0, last_visit_at=nil.
	statsBefore, err := store.GetLinkStats(ctx, "custom1")
	if err != nil {
		t.Fatalf("GetLinkStats: %v", err)
	}
	if statsBefore.Visits != 0 || statsBefore.LastVisitAt != nil {
		t.Fatalf("expected 0 visits and nil LastVisitAt, got %+v", statsBefore)
	}

	// Track visit increments counter and sets last_visit_at.
	target, err := store.GetAndTrackLink(ctx, "custom1")
	if err != nil {
		t.Fatalf("GetAndTrackLink: %v", err)
	}
	if target != "https://example.com" {
		t.Fatalf("expected https://example.com, got %q", target)
	}

	// Reading stats twice must not increment visits.
	for i := 0; i < 2; i++ {
		statsAfter, err := store.GetLinkStats(ctx, "custom1")
		if err != nil {
			t.Fatalf("GetLinkStats (%d): %v", i, err)
		}
		if statsAfter.Visits != 1 || statsAfter.LastVisitAt == nil {
			t.Fatalf("expected 1 visit and non-nil LastVisitAt, got %+v", statsAfter)
		}
	}

	// Delete removes link and subsequent lookups return ErrNotFound.
	if err := store.DeleteLink(ctx, "custom1"); err != nil {
		t.Fatalf("DeleteLink: %v", err)
	}
	if err := store.DeleteLink(ctx, "custom1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on second delete, got %v", err)
	}
	if _, err := store.GetLinkStats(ctx, "custom1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on stats after delete, got %v", err)
	}

	// Reset clears table and resets AUTOINCREMENT sequence back to 1.
	if err := store.Reset(); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	afterReset, err := store.CreateLink("https://pkg.go.dev", "")
	if err != nil {
		t.Fatalf("CreateLink after reset: %v", err)
	}
	if afterReset.ID != 1 {
		t.Fatalf("expected ID=1 after reset, got %d", afterReset.ID)
	}
}

func TestPersistenceAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "persist.db")

	store1, err := New(dbPath)
	if err != nil {
		t.Fatalf("New store1: %v", err)
	}
	if _, err := store1.CreateLink("https://sqlite.org", "persist1"); err != nil {
		t.Fatalf("CreateLink: %v", err)
	}
	if _, err := store1.GetAndTrackLink(ctx, "persist1"); err != nil {
		t.Fatalf("GetAndTrackLink: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("Close store1: %v", err)
	}

	// Reopen same database file.
	store2, err := New(dbPath)
	if err != nil {
		t.Fatalf("New store2: %v", err)
	}
	defer func() { _ = store2.Close() }()

	stats, err := store2.GetLinkStats(ctx, "persist1")
	if err != nil {
		t.Fatalf("GetLinkStats after reopen: %v", err)
	}
	if stats.Visits != 1 || stats.LastVisitAt == nil {
		t.Fatalf("expected persisted visit count 1, got %+v", stats)
	}
}