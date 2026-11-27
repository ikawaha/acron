package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Check is how a job finds what to do before it runs: a command that writes
// the items, one a line. With none, the run ends as no_items and the job is
// not run.
type Check struct {
	Command         string        `json:"command"`
	Timeout         time.Duration `json:"timeout"`           // of the command
	Dedupe          bool          `json:"dedupe"`            // leave out the items done
	DedupeTTL       time.Duration `json:"dedupe_ttl"`        // how long an item is kept as done
	MaxItems        int           `json:"max_items"`         // items a run takes; the others wait for the next
	MaxItemAttempts int           `json:"max_item_attempts"` // failures after which an item is dead
	Mode            string        `json:"mode,omitempty"`    // CheckBatch (the default) or CheckPerItem
}

// Modes of a check: how the job gets the items.
const (
	CheckBatch   = "batch"    // one process with all the items
	CheckPerItem = "per_item" // a process for each item, one after another, in the same run
)

// PerItem reports whether the job runs a process for each item.
func (c *Check) PerItem() bool { return c != nil && c.Mode == CheckPerItem }

// Defaults and limits of Check.
const (
	DefaultCheckTimeout    = time.Minute
	DefaultDedupeTTL       = 30 * 24 * time.Hour
	DefaultMaxItems        = 10
	DefaultMaxItemAttempts = 3
)

// Item is a line the check wrote: the key before the first tab, which tells
// whether it was done, and the line, which the job gets.
type Item struct {
	Key  string `json:"key"`
	Line string `json:"line"`
}

// States of a seen item.
const (
	ItemDone   = "done"   // a run with it succeeded
	ItemFailed = "failed" // runs with it failed, fewer than MaxItemAttempts times
	ItemDead   = "dead"   // runs with it failed MaxItemAttempts times: it is left out until reset
)

// SeenItem is an item a run of a job took.
type SeenItem struct {
	Key       string
	Status    string
	Attempts  int // runs with it that failed
	FirstSeen time.Time
	UpdatedAt time.Time
	RunID     int64 // the latest run with it
}

// SeenItems returns the items the runs of a job took, by key.
func (s *Store) SeenItems(ctx context.Context, jobID int64) (map[string]SeenItem, error) {
	list, err := s.ListItems(ctx, jobID)
	if err != nil {
		return nil, err
	}
	m := make(map[string]SeenItem, len(list))
	for _, it := range list {
		m[it.Key] = it
	}
	return m, nil
}

// ListItems returns the items the runs of a job took, the latest first.
func (s *Store) ListItems(ctx context.Context, jobID int64) ([]SeenItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, status, attempts, first_seen, updated_at, run_id
		FROM seen_items WHERE job_id=? ORDER BY updated_at DESC, key`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeenItem
	for rows.Next() {
		var (
			it         SeenItem
			first, upd int64
			run        sql.NullInt64
		)
		if err := rows.Scan(&it.Key, &it.Status, &it.Attempts, &first, &upd, &run); err != nil {
			return nil, err
		}
		it.FirstSeen, it.UpdatedAt, it.RunID = time.Unix(first, 0), time.Unix(upd, 0), run.Int64
		out = append(out, it)
	}
	return out, rows.Err()
}

// MarkItems records how a run with the items ended: done when it
// succeeded; otherwise one more failure each, and dead at maxAttempts.
func (s *Store) MarkItems(ctx context.Context, jobID, runID int64, keys []string, success bool, maxAttempts int) error {
	if len(keys) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, k := range keys {
		if success {
			_, err = tx.ExecContext(ctx, `INSERT INTO seen_items (job_id, key, status, attempts, first_seen, updated_at, run_id)
				VALUES (?, ?, ?, 0, ?, ?, ?)
				ON CONFLICT(job_id, key) DO UPDATE SET status=excluded.status, updated_at=excluded.updated_at, run_id=excluded.run_id`,
				jobID, k, ItemDone, now, now, runID)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO seen_items (job_id, key, status, attempts, first_seen, updated_at, run_id)
				VALUES (?, ?, CASE WHEN 1 >= ? THEN ? ELSE ? END, 1, ?, ?, ?)
				ON CONFLICT(job_id, key) DO UPDATE SET attempts=attempts+1,
					status=CASE WHEN status=? THEN status WHEN attempts+1 >= ? THEN ? ELSE ? END,
					updated_at=excluded.updated_at, run_id=excluded.run_id`,
				jobID, k, maxAttempts, ItemDead, ItemFailed, now, now, runID,
				ItemDone, maxAttempts, ItemDead, ItemFailed)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ForgetDone removes the items of a job that were done before since, so
// that the table does not grow for ever; they are new again if the check
// writes them.
func (s *Store) ForgetDone(ctx context.Context, jobID int64, since time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM seen_items WHERE job_id=? AND status=? AND updated_at < ?`, jobID, ItemDone, since.Unix())
	return err
}

// ErrNoStatus is returned by ResetItems for a status that items do not have.
var ErrNoStatus = errors.New("give an item status: done, failed or dead")

// ResetItems forgets items of a job, so that the check finds them new: the
// ones of the keys, or else those of the status, or else all. It returns
// how many it forgot.
func (s *Store) ResetItems(ctx context.Context, jobID int64, keys []string, status string) (int64, error) {
	var (
		res sql.Result
		err error
	)
	switch {
	case len(keys) > 0:
		var n int64
		for _, k := range keys {
			if res, err = s.db.ExecContext(ctx, `DELETE FROM seen_items WHERE job_id=? AND key=?`, jobID, k); err != nil {
				return n, err
			}
			c, _ := res.RowsAffected()
			n += c
		}
		return n, nil
	case status != "":
		if status != ItemDone && status != ItemFailed && status != ItemDead {
			return 0, ErrNoStatus
		}
		res, err = s.db.ExecContext(ctx, `DELETE FROM seen_items WHERE job_id=? AND status=?`, jobID, status)
	default:
		res, err = s.db.ExecContext(ctx, `DELETE FROM seen_items WHERE job_id=?`, jobID)
	}
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
