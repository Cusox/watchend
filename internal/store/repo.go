package store

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	repoSelect      = `SELECT id,owner,name,full_name,description,readme,html_url,default_branch,stars,archived,topics,note,created_at,updated_at,starred_at,language,license,categories,tags FROM repositories`
	repoSearchWhere = ` WHERE lower(full_name || ' ' || description || ' ' || language || ' ' || license || ' ' || categories || ' ' || tags || ' ' || note) LIKE lower(?)`
)

type Repository struct {
	ID                                                                                    int64
	Owner, Name, FullName, Description, ReadMe, HTMLURL, DefaultBranch, Language, License string
	Stars                                                                                 int
	Archived                                                                              bool
	Topics, Categories, Tags                                                              []string
	Note                                                                                  string
	CreatedAt, UpdatedAt, StarredAt                                                       time.Time
}

func (s *Store) UpsertRepository(ctx context.Context, r Repository) error {
	archived := 0
	if r.Archived {
		archived = 1
	}
	_, err := s.db.ExecContext(
		ctx,
		`INSERT INTO repositories(id,owner,name,full_name,description,readme,html_url,default_branch,stars,archived,topics,note,created_at,updated_at,starred_at,language,license,categories,tags) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,name=excluded.name,full_name=excluded.full_name,description=excluded.description,html_url=excluded.html_url,default_branch=excluded.default_branch,stars=excluded.stars,archived=excluded.archived,topics=excluded.topics,updated_at=excluded.updated_at,starred_at=excluded.starred_at,language=excluded.language,license=excluded.license`,
		r.ID, r.Owner, r.Name, r.FullName, r.Description, r.ReadMe, r.HTMLURL, r.DefaultBranch, r.Stars, archived,
		strings.Join(r.Topics, ","), r.Note, r.CreatedAt.Unix(), r.UpdatedAt.Unix(), r.StarredAt.Unix(),
		r.Language, r.License, strings.Join(r.Categories, ","), strings.Join(r.Tags, ","),
	)
	return err
}

func (s *Store) DeleteRepositoriesExcept(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM repositories`)
		return err
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM repositories WHERE id NOT IN (`+placeholders+`)`, args...)
	return err
}

func (s *Store) UpdateRepositoryDetails(ctx context.Context, id int64, note string, categories, tags []string) error {
	if id <= 0 {
		return errors.New("repository ID must be positive")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE repositories SET note=?,categories=?,tags=? WHERE id=?`, note, strings.Join(categories, ","), strings.Join(tags, ","), id)
	return err
}

func (s *Store) RandomRepository(ctx context.Context, search string) (Repository, error) {
	query := repoSelect
	var args []any
	if search = strings.TrimSpace(search); search != "" {
		query += repoSearchWhere
		args = append(args, "%"+search+"%")
	}
	query += ` ORDER BY RANDOM() LIMIT 1`

	repo, err := scanRepository(s.db.QueryRowContext(ctx, query, args...).Scan)
	return repo, notFound(err)
}

func (s *Store) RepositoryByID(ctx context.Context, id int64) (Repository, error) {
	repo, err := scanRepository(s.db.QueryRowContext(ctx, repoSelect+` WHERE id=?`, id).Scan)
	return repo, notFound(err)
}

func (s *Store) DailyRandomRepositories(ctx context.Context, date string, limit int) ([]Repository, error) {
	if limit <= 0 {
		return nil, nil
	}

	rows, err := s.db.QueryContext(ctx, `SELECT id FROM repositories`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type scoredID struct {
		id   int64
		hash [32]byte
	}
	var scored []scoredID
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		scored = append(scored, scoredID{
			id:   id,
			hash: sha256.Sum256([]byte(date + ":" + strconv.FormatInt(id, 10))),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(scored) == 0 {
		return nil, nil
	}

	slices.SortFunc(scored, func(a, b scoredID) int {
		if c := bytes.Compare(a.hash[:], b.hash[:]); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	scored = scored[:min(limit, len(scored))]

	placeholders := strings.TrimRight(strings.Repeat("?,", len(scored)), ",")
	args := make([]any, len(scored))
	for i, sID := range scored {
		args[i] = sID.id
	}

	repoRows, err := s.db.QueryContext(ctx, repoSelect+` WHERE id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer repoRows.Close()

	repos, err := scanRepositories(repoRows)
	if err != nil {
		return nil, err
	}

	byID := make(map[int64]Repository, len(repos))
	for _, r := range repos {
		byID[r.ID] = r
	}

	result := make([]Repository, 0, len(scored))
	for _, sID := range scored {
		if r, ok := byID[sID.id]; ok {
			result = append(result, r)
		}
	}
	return result, nil
}

func (s *Store) ListRepositories(ctx context.Context, limit, offset int, sort, direction, search string) ([]Repository, bool, error) {
	if limit <= 0 {
		limit = 24
	}
	if offset < 0 {
		offset = 0
	}

	column := "stars"
	switch sort {
	case "updated":
		column = "updated_at"
	case "name":
		column = "full_name"
	case "starred":
		column = "starred_at"
	}

	order := "DESC"
	if direction == "asc" {
		order = "ASC"
	}

	query := repoSelect
	var args []any
	if search = strings.TrimSpace(search); search != "" {
		query += repoSearchWhere
		args = append(args, "%"+search+"%")
	}
	query += ` ORDER BY ` + column + ` ` + order + `, full_name ASC, id ASC LIMIT ? OFFSET ?`
	args = append(args, limit+1, offset)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	all, err := scanRepositories(rows)
	if err != nil {
		return nil, false, err
	}
	hasMore := len(all) > limit
	if hasMore {
		all = all[:limit]
	}
	return all, hasMore, nil
}

func scanRepositories(rows *sql.Rows) ([]Repository, error) {
	var repos []Repository
	for rows.Next() {
		r, err := scanRepository(rows.Scan)
		if err != nil {
			return nil, err
		}
		repos = append(repos, r)
	}
	return repos, rows.Err()
}

func scanRepository(scan func(...any) error) (Repository, error) {
	var r Repository
	var archived int
	var topics, categories, tags string
	var created, updated, starred int64

	if err := scan(
		&r.ID, &r.Owner, &r.Name, &r.FullName, &r.Description, &r.ReadMe, &r.HTMLURL, &r.DefaultBranch,
		&r.Stars, &archived, &topics, &r.Note, &created, &updated, &starred, &r.Language, &r.License,
		&categories, &tags,
	); err != nil {
		return Repository{}, err
	}

	r.Archived = archived != 0
	r.Topics = splitCSV(topics)
	r.Categories = splitCSV(categories)
	r.Tags = splitCSV(tags)
	r.CreatedAt = time.Unix(created, 0).UTC()
	r.UpdatedAt = time.Unix(updated, 0).UTC()
	r.StarredAt = time.Unix(starred, 0).UTC()
	return r, nil
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}
