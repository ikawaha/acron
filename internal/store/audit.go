package store

import (
	"context"

	"time"
)

// AuditKeep is how many entries of the audit the store keeps: the oldest
// go past it.
const AuditKeep = 10000

// AuditEntry is an operation that changed or ran something: who (the kind of
// their identity, its name and role), what (the action, such as run_job or
// POST /api/jobs/x/run), on what (the job or the group, or the key), when,
// and how it ended (the HTTP status).
type AuditEntry struct {
	ID     int64
	At     time.Time
	Kind   string
	Name   string
	Role   string
	Action string
	Target string
	Status int
}

// AddAudit records an entry, and forgets the oldest past AuditKeep.
func (s *Store) AddAudit(ctx context.Context, e *AuditEntry) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO audit (at, kind, name, role, action, target, status) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.At.Unix(), e.Kind, e.Name, e.Role, e.Action, e.Target, e.Status)
	if err != nil {
		return err
	}
	if e.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	if e.ID%100 == 0 {
		_, err = s.db.ExecContext(ctx, `DELETE FROM audit WHERE id <= ?`, e.ID-AuditKeep)
	}
	return err
}

// Audit lists the entries, the newest first: of target when it is not
// empty, before the ID before when it is not 0, limit of them.
func (s *Store) Audit(ctx context.Context, target string, before int64, limit int) ([]AuditEntry, error) {
	q := `SELECT id, at, kind, name, role, action, target, status FROM audit WHERE 1=1`
	var args []any
	if target != "" {
		q += ` AND target = ?`
		args = append(args, target)
	}
	if before > 0 {
		q += ` AND id < ?`
		args = append(args, before)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at int64
		if err := rows.Scan(&e.ID, &at, &e.Kind, &e.Name, &e.Role, &e.Action, &e.Target, &e.Status); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0)
		out = append(out, e)
	}
	return out, rows.Err()
}
