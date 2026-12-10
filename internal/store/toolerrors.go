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

// ToolErrorFilter tells which of the failed calls of tools to list.
type ToolErrorFilter struct {
	JobID  int64     // the calls of the runs of this job; 0 for all jobs
	Tool   string    // the calls of this tool; "" for all tools
	Since  time.Time // the calls since then; zero for all
	Before int64     // the calls of IDs below this, for a page; 0 for the latest
}

// where is the condition of f on tool_errors e and runs r, without Before
// when page is false.
func (f ToolErrorFilter) where(page bool) (string, []any) {
	q, args := "1=1", []any(nil)
	if f.JobID != 0 {
		q, args = q+" AND r.job_id=?", append(args, f.JobID)
	}
	if f.Tool != "" {
		q, args = q+" AND e.tool=?", append(args, f.Tool)
	}
	if !f.Since.IsZero() {
		q, args = q+" AND e.at>=?", append(args, f.Since.UnixMilli())
	}
	if page && f.Before != 0 {
		q, args = q+" AND e.id<?", append(args, f.Before)
	}
	return q, args
}

// ToolErrorRow is a failed call of a tool with its run and the name of its
// job.
type ToolErrorRow struct {
	ID    int64
	RunID int64
	Job   string
	ToolError
}

const toolErrorsFrom = ` FROM tool_errors e JOIN runs r ON r.id=e.run_id LEFT JOIN jobs j ON j.id=r.job_id`

// ListToolErrors returns the failed calls of tools that f lets in, the
// latest recorded first, up to limit, and how many there are on all pages.
func (s *Store) ListToolErrors(ctx context.Context, f ToolErrorFilter, limit int) ([]ToolErrorRow, int, error) {
	var total int
	cond, args := f.where(false)
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+toolErrorsFrom+` WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	cond, args = f.where(true)
	rows, err := s.db.QueryContext(ctx, `SELECT e.id, e.run_id, COALESCE(j.name, ''), e.at, e.item, e.tool, e.call, e.message`+toolErrorsFrom+
		` WHERE `+cond+` ORDER BY e.id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []ToolErrorRow
	for rows.Next() {
		var (
			e  ToolErrorRow
			at int64
		)
		if err := rows.Scan(&e.ID, &e.RunID, &e.Job, &at, &e.Item, &e.Tool, &e.Call, &e.Message); err != nil {
			return nil, 0, err
		}
		e.At = time.UnixMilli(at)
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// ToolErrorCount is a call of a tool that failed, counted over the failed
// calls that a filter lets in.
type ToolErrorCount struct {
	Job, Tool, Call string
	Count, Runs     int // how many times it failed, and in how many runs
	LastAt          time.Time
	LastMessage     string
}

// ToolErrorCounts counts the failed calls that f lets in (on all pages) by
// job and call, those that failed in the most runs first, then the most
// times, then the latest; n of them at most.
func (s *Store) ToolErrorCounts(ctx context.Context, f ToolErrorFilter, n int) ([]ToolErrorCount, error) {
	cond, args := f.where(false)
	// SQLite takes the bare columns (the message) from the row of MAX(e.id).
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(j.name, ''), e.tool, e.call, COUNT(*), COUNT(DISTINCT e.run_id), MAX(e.id), e.at, e.message`+toolErrorsFrom+
		` WHERE `+cond+` GROUP BY r.job_id, e.call ORDER BY COUNT(DISTINCT e.run_id) DESC, COUNT(*) DESC, MAX(e.id) DESC LIMIT ?`, append(args, n)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ToolErrorCount
	for rows.Next() {
		var (
			c      ToolErrorCount
			lastID int64
			at     int64
		)
		if err := rows.Scan(&c.Job, &c.Tool, &c.Call, &c.Count, &c.Runs, &lastID, &at, &c.LastMessage); err != nil {
			return nil, err
		}
		c.LastAt = time.UnixMilli(at)
		out = append(out, c)
	}
	return out, rows.Err()
}

// ToolCallTotals tells how many prompt runs of the job jobID (0 for all)
// ended since then (zero for all), how many calls of tools they made and how
// many of those failed.
func (s *Store) ToolCallTotals(ctx context.Context, jobID int64, since time.Time) (runs, calls, failed int, err error) {
	q := `SELECT COUNT(*), COALESCE(SUM(r.tool_calls), 0), COALESCE(SUM(r.failed_tool_calls), 0) FROM runs r JOIN jobs j ON j.id=r.job_id
		WHERE j.kind=? AND r.finished_at IS NOT NULL AND r.status NOT IN (?, ?)`
	args := []any{KindPrompt, StatusSkipped, StatusNoItems}
	if jobID != 0 {
		q, args = q+` AND r.job_id=?`, append(args, jobID)
	}
	if !since.IsZero() {
		q, args = q+` AND r.finished_at>=?`, append(args, since.Unix())
	}
	err = s.db.QueryRowContext(ctx, q, args...).Scan(&runs, &calls, &failed)
	return runs, calls, failed, err
}
