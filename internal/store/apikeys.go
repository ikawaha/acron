package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// The roles of the clients of a server (API keys) and of the people of its
// dashboard: RoleRead sees, RoleWrite also changes and runs.
const (
	RoleRead  = "read"
	RoleWrite = "write"
)

// APIKey is a key of a client of the server: its name, role and when it was
// made and last used. The store keeps the hash of its value, not the value.
type APIKey struct {
	Name       string
	Role       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// ErrKeyExists is returned when an API key of the name exists.
var ErrKeyExists = errors.New("an API key of the name exists")

// CreateAPIKey saves a key of name and role, of the hash of its value.
func (s *Store) CreateAPIKey(ctx context.Context, name, role, hash string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_keys (name, role, hash, created_at) VALUES (?, ?, ?, ?)`, name, role, hash, now.Unix())
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return ErrKeyExists
	}
	return err
}

// APIKeyRole is the name and the role of the key of the hash, false for no
// such key. It notes that the key was used at now, at most once a minute.
func (s *Store) APIKeyRole(ctx context.Context, hash string, now time.Time) (name, role string, ok bool, err error) {
	var last sql.NullInt64
	err = s.db.QueryRowContext(ctx, `SELECT name, role, last_used_at FROM api_keys WHERE hash = ?`, hash).Scan(&name, &role, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if !last.Valid || now.Unix()-last.Int64 >= 60 {
		if _, err := s.db.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ? WHERE name = ?`, now.Unix(), name); err != nil {
			return "", "", false, err
		}
	}
	return name, role, true, nil
}

// APIKeys lists the keys by name.
func (s *Store) APIKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, role, created_at, last_used_at FROM api_keys ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []APIKey
	for rows.Next() {
		var k APIKey
		var created int64
		var last sql.NullInt64
		if err := rows.Scan(&k.Name, &k.Role, &created, &last); err != nil {
			return nil, err
		}
		k.CreatedAt = time.Unix(created, 0)
		if last.Valid {
			t := time.Unix(last.Int64, 0)
			k.LastUsedAt = &t
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// DeleteAPIKey forgets the key of name; false when there is none.
func (s *Store) DeleteAPIKey(ctx context.Context, name string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_keys WHERE name = ?`, name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
