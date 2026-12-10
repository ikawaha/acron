package store

import (
	"context"
	"time"
)

// saveToolErrors keeps the calls of tools that failed in run (its
// ToolErrors), in place of those kept before. A call that tells no time
// takes the end of the run.
func saveToolErrors(ctx context.Context, db execer, r *Run) error {
	if _, err := db.ExecContext(ctx, `DELETE FROM tool_errors WHERE run_id=?`, r.ID); err != nil {
		return err
	}
	end := time.Now()
	if r.FinishedAt != nil {
		end = *r.FinishedAt
	}
	for _, e := range r.ToolErrors {
		at := e.At
		if at.IsZero() {
			at = end
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO tool_errors (run_id, at, item, tool, call, message) VALUES (?, ?, ?, ?, ?, ?)`,
			r.ID, at.UnixMilli(), e.Item, e.Tool, e.Call, e.Message); err != nil {
			return err
		}
	}
	return nil
}

// RunToolErrors returns the calls of tools that failed in the run id, in
// the order they were made.
func (s *Store) RunToolErrors(ctx context.Context, id int64) ([]ToolError, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, item, tool, call, message FROM tool_errors WHERE run_id=? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ToolError
	for rows.Next() {
		var (
			e  ToolError
			at int64
		)
		if err := rows.Scan(&at, &e.Item, &e.Tool, &e.Call, &e.Message); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at)
		out = append(out, e)
	}
	return out, rows.Err()
}
