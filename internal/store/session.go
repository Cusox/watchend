package store

import (
	"context"
	"time"
)

type Session struct {
	ID                              int64
	UserID                          int64
	TokenHash                       []byte
	ExpiresAt, CreatedAt, UpdatedAt time.Time
}

func (s *Store) CreateSession(ctx context.Context, userID int64, tokenHash []byte, expiresAt time.Time) (Session, error) {
	now := time.Now().UTC()

	result, err := s.db.ExecContext(ctx, `INSERT INTO sessions(user_id,token_hash,expires_at,created_at,updated_at) VALUES(?,?,?,?,?)`, userID, tokenHash, expiresAt.Unix(), now.Unix(), now.Unix())
	if err != nil {
		return Session{}, err
	}

	id, err := result.LastInsertId()
	if err != nil {
		return Session{}, err
	}

	return Session{
		ID:        id,
		UserID:    userID,
		TokenHash: tokenHash,
		ExpiresAt: expiresAt.UTC(),
		CreatedAt: now,
		UpdatedAt: now,
	}, nil
}

func (s *Store) DeleteSession(ctx context.Context, hash []byte) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash=?`, hash)
	return err
}

func (s *Store) DeleteExpiredSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at<=?`, time.Now().Unix())
	return err
}

func (s *Store) SessionByTokenHash(ctx context.Context, hash []byte) (Session, error) {
	var v Session
	var expires, created, updated int64

	err := s.db.QueryRowContext(ctx, `SELECT id,user_id,token_hash,expires_at,created_at,updated_at FROM sessions WHERE token_hash=? AND expires_at>?`, hash, time.Now().Unix()).Scan(
		&v.ID, &v.UserID, &v.TokenHash, &expires, &created, &updated,
	)
	if err != nil {
		return Session{}, notFound(err)
	}
	v.ExpiresAt = time.Unix(expires, 0).UTC()
	v.CreatedAt = time.Unix(created, 0).UTC()
	v.UpdatedAt = time.Unix(updated, 0).UTC()

	return v, nil
}
