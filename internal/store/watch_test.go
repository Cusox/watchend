package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cusox/watchend/internal/store"
)

func TestWatchAndUpdatesStore(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "watchend.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	w, err := db.CreateWatch(ctx, "watchend", "github", "cusox/watchend")
	if err != nil {
		t.Fatalf("create watch: %v", err)
	}
	if !w.LastCheckedAt.IsZero() {
		t.Fatalf("new watch should have zero LastCheckedAt, got %v", w.LastCheckedAt)
	}

	if _, err := db.CreateWatch(ctx, "dup", "github", "cusox/watchend"); !errors.Is(err, store.ErrAlreadyExists) {
		t.Fatalf("duplicate CreateWatch err = %v, want ErrAlreadyExists", err)
	}

	if err := db.UpdateWatchError(ctx, w.ID, "temporary error"); err != nil {
		t.Fatalf("UpdateWatchError: %v", err)
	}
	got, err := db.WatchByID(ctx, w.ID)
	if err != nil {
		t.Fatalf("WatchByID: %v", err)
	}
	if got.LastError != "temporary error" || !got.LastCheckedAt.IsZero() {
		t.Fatalf("unexpected state after error: %+v", got)
	}

	checkedAt := time.Now().UTC().Truncate(time.Second)
	if err := db.UpdateWatchState(ctx, w.ID, "v1.0.0", `["v1.0.0"]`, checkedAt); err != nil {
		t.Fatalf("UpdateWatchState: %v", err)
	}
	got, err = db.WatchByID(ctx, w.ID)
	if err != nil {
		t.Fatalf("WatchByID: %v", err)
	}
	if got.LastError != "" || got.LastVersion != "v1.0.0" || !got.LastCheckedAt.Equal(checkedAt) {
		t.Fatalf("unexpected state after UpdateWatchState: %+v", got)
	}

	list, err := db.ListWatches(ctx)
	if err != nil || len(list) != 1 || list[0].ID != w.ID {
		t.Fatalf("ListWatches = %+v, err = %v", list, err)
	}

	u := store.WatchUpdate{
		WatchID:     w.ID,
		WatchName:   w.Name,
		WatchKind:   w.Kind,
		EntryKey:    "rel-1",
		Version:     "v1.1.0",
		Title:       "v1.1.0",
		URL:         "https://github.com/cusox/watchend/releases/tag/v1.1.0",
		Changelog:   "Added RSS digest",
		PublishedAt: checkedAt,
		DetectedAt:  checkedAt,
		DigestDate:  "2026-12-10",
	}
	if err := db.InsertWatchUpdate(ctx, u); err != nil {
		t.Fatalf("InsertWatchUpdate: %v", err)
	}
	if err := db.InsertWatchUpdate(ctx, u); err != nil {
		t.Fatalf("duplicate InsertWatchUpdate should be ignored: %v", err)
	}

	old := u
	old.EntryKey = "rel-0"
	old.Version = "v1.0.0"
	old.DigestDate = "2026-11-01"
	if err := db.InsertWatchUpdate(ctx, old); err != nil {
		t.Fatalf("InsertWatchUpdate old: %v", err)
	}

	ranged, err := db.ListWatchUpdatesByDateRange(ctx, "2026-12-01", "2026-12-11")
	if err != nil || len(ranged) != 1 || ranged[0].EntryKey != "rel-1" {
		t.Fatalf("ListWatchUpdatesByDateRange = %+v, err = %v", ranged, err)
	}

	recent, err := db.ListRecentWatchUpdates(ctx, 10)
	if err != nil || len(recent) != 2 {
		t.Fatalf("ListRecentWatchUpdates = %+v, err = %v", recent, err)
	}

	if err := db.DeleteOldWatchUpdates(ctx, "2026-12-01"); err != nil {
		t.Fatalf("DeleteOldWatchUpdates: %v", err)
	}
	recent, err = db.ListRecentWatchUpdates(ctx, 10)
	if err != nil || len(recent) != 1 || recent[0].EntryKey != "rel-1" {
		t.Fatalf("after cleanup ListRecentWatchUpdates = %+v, err = %v", recent, err)
	}

	if err := db.DeleteWatch(ctx, w.ID); err != nil {
		t.Fatalf("DeleteWatch: %v", err)
	}
	if _, err := db.WatchByID(ctx, w.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("WatchByID after delete = %v, want ErrNotFound", err)
	}
	recent, err = db.ListRecentWatchUpdates(ctx, 10)
	if err != nil || len(recent) != 0 {
		t.Fatalf("cascade delete failed, remaining updates = %+v, err = %v", recent, err)
	}
}
