package store

import (
	"context"
	"database/sql"
	"errors"
)

// Group is a set of jobs that share a resource, such as a server they call:
// at most MaxConcurrent slots of it are taken at a time. Its definition comes
// from its file.
type Group struct {
	Name          string
	Description   string
	MaxConcurrent int
	FileHash      string // SHA-256 of the content of the file: the version of the definition
}

// ReplaceGroups makes the index of the groups hold these, and only these.
func (s *Store) ReplaceGroups(ctx context.Context, groups []*Group) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM groups`); err != nil {
		return err
	}
	for _, g := range groups {
		if _, err := tx.ExecContext(ctx, `INSERT INTO groups (name, description, max_concurrent, file_hash) VALUES (?, ?, ?, ?)`,
			g.Name, g.Description, g.MaxConcurrent, g.FileHash); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListGroups returns the groups, by name.
func (s *Store) ListGroups(ctx context.Context) ([]*Group, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, description, max_concurrent, file_hash FROM groups ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var groups []*Group
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.Name, &g.Description, &g.MaxConcurrent, &g.FileHash); err != nil {
			return nil, err
		}
		groups = append(groups, &g)
	}
	return groups, rows.Err()
}

// GetGroup returns a group by name.
func (s *Store) GetGroup(ctx context.Context, name string) (*Group, error) {
	var g Group
	err := s.db.QueryRowContext(ctx, `SELECT name, description, max_concurrent, file_hash FROM groups WHERE name=?`, name).
		Scan(&g.Name, &g.Description, &g.MaxConcurrent, &g.FileHash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &g, err
}

// JobsInGroup returns the names of the indexed jobs that are in a group.
func (s *Store) JobsInGroup(ctx context.Context, name string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT j.name FROM jobs j, json_each(j.groups) g WHERE g.value=? ORDER BY j.name`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}
