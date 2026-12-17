package catalog

import (
	"context"
	"path/filepath"
	"testing"
)

func TestCatalogStoreSeedAndCRUD(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	store, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	seedPath := filepath.Join("..", "..", "seed", "manga.json")
	n, err := store.SeedIfEmpty(context.Background(), seedPath)
	if err != nil {
		t.Fatalf("SeedIfEmpty: %v", err)
	}
	if n < 30 {
		t.Fatalf("expected >= 30 seeded manga, got %d", n)
	}

	// Second call must be a no-op because catalog is non-empty.
	n2, err := store.SeedIfEmpty(context.Background(), seedPath)
	if err != nil {
		t.Fatalf("second SeedIfEmpty: %v", err)
	}
	if n2 != 0 {
		t.Fatalf("expected 0 on second seed, got %d", n2)
	}

	results, err := store.SearchManga(context.Background(), "One Piece")
	if err != nil || len(results) == 0 {
		t.Fatalf("SearchManga failed: len=%d err=%v", len(results), err)
	}

	updated, err := store.UpdateChapters(context.Background(), "one-piece", 1126)
	if err != nil {
		t.Fatalf("UpdateChapters: %v", err)
	}
	if updated.TotalChapters != 1126 {
		t.Fatalf("expected 1126 chapters, got %d", updated.TotalChapters)
	}
}
