package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Sessions are the logins of the dashboard. The store keeps the hash of each
// session (the cookie of the browser holds the value), with when it expires.

// CreateSession saves a session that expires at exp, and forgets the sessions
// that expired.
func (s *Store) CreateSession(ctx context.Context, hash, email string, now, exp time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now.Unix()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (hash, created_at, expires_at, email) VALUES (?, ?, ?, ?)`, hash, now.Unix(), exp.Unix(), email)
	return err
}

// Session reports whether the session is saved and not expired at now,
// when it expires, and whose it is: the e-mail address of a person who
// logged in with the OIDC provider, or "" for a login of `acron ui`.
func (s *Store) Session(ctx context.Context, hash string, now time.Time) (time.Time, string, bool, error) {
	var exp int64
	var email string
	err := s.db.QueryRowContext(ctx, `SELECT expires_at, email FROM sessions WHERE hash = ? AND expires_at > ?`, hash, now.Unix()).Scan(&exp, &email)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, "", false, nil
	}
	if err != nil {
		return time.Time{}, "", false, err
	}
	return time.Unix(exp, 0), email, true, nil
}

// ExtendSession moves when the session expires to exp.
func (s *Store) ExtendSession(ctx context.Context, hash string, exp time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET expires_at = ? WHERE hash = ?`, exp.Unix(), hash)
	return err
}

// DeleteSession forgets a session (a logout).
func (s *Store) DeleteSession(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE hash = ?`, hash)
	return err
}

// DeleteSessions forgets all the sessions, and returns how many were not
// expired at now.
func (s *Store) DeleteSessions(ctx context.Context, now time.Time) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE expires_at > ?`, now.Unix()).Scan(&n); err != nil {
		return 0, err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions`)
	return n, err
}
