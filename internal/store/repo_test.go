package store_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cusox/watchend/internal/store"
)

func TestDailyRandomRepositories(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "watchend.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	empty, err := db.DailyRandomRepositories(ctx, "2026-11-25", 10)
	if err != nil {
		t.Fatalf("empty DailyRandomRepositories: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("got %d repos on empty DB, want 0", len(empty))
	}

	now := time.Now().UTC()
	insertRepo := func(id int64) {
		t.Helper()
		err := db.UpsertRepository(ctx, store.Repository{
			ID:        id,
			Owner:     "cusox",
			Name:      fmt.Sprintf("repo-%d", id),
			FullName:  fmt.Sprintf("cusox/repo-%d", id),
			HTMLURL:   fmt.Sprintf("https://github.com/cusox/repo-%d", id),
			Stars:     int(id * 10),
			CreatedAt: now,
			UpdatedAt: now,
			StarredAt: now,
		})
		if err != nil {
			t.Fatalf("upsert repo %d: %v", id, err)
		}
	}

	for id := int64(1); id <= 3; id++ {
		insertRepo(id)
	}
	few, err := db.DailyRandomRepositories(ctx, "2026-11-25", 10)
	if err != nil {
		t.Fatalf("few DailyRandomRepositories: %v", err)
	}
	if len(few) != 3 {
		t.Fatalf("got %d repos when DB has 3, want 3", len(few))
	}

	for id := int64(4); id <= 15; id++ {
		insertRepo(id)
	}

	day1A, err := db.DailyRandomRepositories(ctx, "2026-11-25", 10)
	if err != nil {
		t.Fatalf("day1A: %v", err)
	}
	day1B, err := db.DailyRandomRepositories(ctx, "2026-11-25", 10)
	if err != nil {
		t.Fatalf("day1B: %v", err)
	}
	day2, err := db.DailyRandomRepositories(ctx, "2026-11-26", 10)
	if err != nil {
		t.Fatalf("day2: %v", err)
	}

	if len(day1A) != 10 {
		t.Fatalf("got %d repos, want 10", len(day1A))
	}

	ids := func(repos []store.Repository) []int64 {
		out := make([]int64, len(repos))
		for i, r := range repos {
			out[i] = r.ID
		}
		return out
	}

	ids1A := ids(day1A)
	ids1B := ids(day1B)
	ids2 := ids(day2)

	seen := map[int64]bool{}
	for _, id := range ids1A {
		if seen[id] {
			t.Fatalf("duplicate repository id %d in %v", id, ids1A)
		}
		seen[id] = true
	}

	if !slices.Equal(ids1A, ids1B) {
		t.Fatalf("same-day calls differed: %v vs %v", ids1A, ids1B)
	}
	if slices.Equal(ids1A, ids2) {
		t.Fatalf("different dates returned identical sequence: %v", ids1A)
	}
}
