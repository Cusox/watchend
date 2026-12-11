package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	watchSelect       = `SELECT id,name,kind,target,last_version,last_seen,last_checked_at,last_error,created_at FROM watches`
	watchUpdateSelect = `SELECT id,watch_id,watch_name,watch_kind,entry_key,version,title,url,changelog,published_at,detected_at,digest_date FROM watch_updates`
)

type Watch struct {
	ID            int64
	Name          string
	Kind          string
	Target        string
	LastVersion   string
	LastSeen      string
	LastCheckedAt time.Time
	LastError     string
	CreatedAt     time.Time
}

type WatchUpdate struct {
	ID          int64
	WatchID     int64
	WatchName   string
	WatchKind   string
	EntryKey    string
	Version     string
	Title       string
	URL         string
	Changelog   string
	PublishedAt time.Time
	DetectedAt  time.Time
	DigestDate  string
}

func (s *Store) CreateWatch(ctx context.Context, name, kind, target string) (Watch, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(
		ctx,
		`INSERT INTO watches(name,kind,target,created_at) VALUES(?,?,?,?)`,
		name, kind, target, now.Unix(),
	)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return Watch{}, ErrAlreadyExists
		}
		return Watch{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Watch{}, err
	}
	return Watch{
		ID:        id,
		Name:      name,
		Kind:      kind,
		Target:    target,
		CreatedAt: now,
	}, nil
}

func (s *Store) ListWatches(ctx context.Context) ([]Watch, error) {
	rows, err := s.db.QueryContext(ctx, watchSelect+` ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var watches []Watch
	for rows.Next() {
		w, err := scanWatch(rows.Scan)
		if err != nil {
			return nil, err
		}
		watches = append(watches, w)
	}
	return watches, rows.Err()
}

func (s *Store) WatchByID(ctx context.Context, id int64) (Watch, error) {
	w, err := scanWatch(s.db.QueryRowContext(ctx, watchSelect+` WHERE id=?`, id).Scan)
	return w, notFound(err)
}

func (s *Store) DeleteWatch(ctx context.Context, id int64) error {
	if id <= 0 {
		return errors.New("watch ID must be positive")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM watches WHERE id=?`, id)
	return err
}

func (s *Store) UpdateWatchState(ctx context.Context, id int64, lastVersion, lastSeen string, checkedAt time.Time) error {
	_, err := s.db.ExecContext(
		ctx,
		`UPDATE watches SET last_version=?,last_seen=?,last_checked_at=?,last_error='' WHERE id=?`,
		lastVersion, lastSeen, checkedAt.Unix(), id,
	)
	return err
}

func (s *Store) UpdateWatchError(ctx context.Context, id int64, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE watches SET last_error=? WHERE id=?`, errMsg, id)
	return err
}

func (s *Store) InsertWatchUpdate(ctx context.Context, u WatchUpdate) error {
	_, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO watch_updates(watch_id,watch_name,watch_kind,entry_key,version,title,url,changelog,published_at,detected_at,digest_date) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		u.WatchID, u.WatchName, u.WatchKind, u.EntryKey, u.Version, u.Title, u.URL, u.Changelog,
		u.PublishedAt.Unix(), u.DetectedAt.Unix(), u.DigestDate,
	)
	return err
}

func (s *Store) ListWatchUpdatesByDateRange(ctx context.Context, startDate, endDate string) ([]WatchUpdate, error) {
	rows, err := s.db.QueryContext(
		ctx,
		watchUpdateSelect+` WHERE digest_date >= ? AND digest_date <= ? ORDER BY digest_date DESC, watch_name ASC, detected_at DESC, id DESC`,
		startDate, endDate,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWatchUpdates(rows)
}

func (s *Store) ListRecentWatchUpdates(ctx context.Context, limit int) ([]WatchUpdate, error) {
	if limit <= 0 {
		limit = 30
	}
	rows, err := s.db.QueryContext(ctx, watchUpdateSelect+` ORDER BY detected_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWatchUpdates(rows)
}

func (s *Store) DeleteOldWatchUpdates(ctx context.Context, beforeDate string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM watch_updates WHERE digest_date < ?`, beforeDate)
	return err
}

func scanWatch(scan func(...any) error) (Watch, error) {
	var w Watch
	var lastChecked, created int64
	if err := scan(
		&w.ID, &w.Name, &w.Kind, &w.Target, &w.LastVersion, &w.LastSeen, &lastChecked, &w.LastError, &created,
	); err != nil {
		return Watch{}, err
	}
	if lastChecked > 0 {
		w.LastCheckedAt = time.Unix(lastChecked, 0).UTC()
	}
	w.CreatedAt = time.Unix(created, 0).UTC()
	return w, nil
}

func scanWatchUpdates(rows *sql.Rows) ([]WatchUpdate, error) {
	var updates []WatchUpdate
	for rows.Next() {
		var u WatchUpdate
		var published, detected int64
		if err := rows.Scan(
			&u.ID, &u.WatchID, &u.WatchName, &u.WatchKind, &u.EntryKey, &u.Version, &u.Title, &u.URL,
			&u.Changelog, &published, &detected, &u.DigestDate,
		); err != nil {
			return nil, err
		}
		if published > 0 {
			u.PublishedAt = time.Unix(published, 0).UTC()
		}
		u.DetectedAt = time.Unix(detected, 0).UTC()
		updates = append(updates, u)
	}
	return updates, rows.Err()
}
