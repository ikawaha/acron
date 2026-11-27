package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Group is a set of jobs that share a resource, such as a server they call:
// at most MaxConcurrent slots of it are taken at a time. Its definition comes
// from its file.
type Group struct {
	Name          string
	Description   string
	MaxConcurrent int
	MinGap        time.Duration // at least this long from a start in the group to the next
	Cooldown      time.Duration // at least this long from an end in the group to the next start
	Queue         string        // QueueStrict or QueueBackfill
	StarveAfter   time.Duration // backfill: a run that waited this long is no longer overtaken
	Blackout      []string      // windows in which no run of the group starts, such as "mon-fri 12:00-13:00"
	Timezone      string        // of the blackout; empty for the time zone of acron
	FileHash      string        // SHA-256 of the content of the file: the version of the definition
}

// The rules for overtaking in the queue of a group.
const (
	// QueueStrict: a run waiting for the group keeps the later runs of the
	// group waiting.
	QueueStrict = "strict"
	// QueueBackfill: a later run takes free slots of the group while an
	// earlier one waits, until that one waited StarveAfter.
	QueueBackfill = "backfill"
)

// DefaultStarveAfter is the StarveAfter of a group that gives none.
const DefaultStarveAfter = 30 * time.Minute

const groupColumns = `name, description, max_concurrent, min_gap_sec, cooldown_sec, queue, starve_after_sec, blackout, timezone, file_hash`

func scanGroup(row scanner) (*Group, error) {
	var (
		g                        Group
		minGap, cooldown, starve int64
		blackout                 string
	)
	err := row.Scan(&g.Name, &g.Description, &g.MaxConcurrent, &minGap, &cooldown, &g.Queue, &starve, &blackout, &g.Timezone, &g.FileHash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	g.MinGap = time.Duration(minGap) * time.Second
	g.Cooldown = time.Duration(cooldown) * time.Second
	g.StarveAfter = time.Duration(starve) * time.Second
	if err := json.Unmarshal([]byte(blackout), &g.Blackout); err != nil {
		return nil, fmt.Errorf("group %s: blackout: %w", g.Name, err)
	}
	return &g, nil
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
		queue := g.Queue
		if queue == "" {
			queue = QueueStrict
		}
		starve := g.StarveAfter
		if starve == 0 {
			starve = DefaultStarveAfter
		}
		blackout, err := json.Marshal(nonNil(g.Blackout))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO groups (`+groupColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			g.Name, g.Description, g.MaxConcurrent, int64(g.MinGap/time.Second), int64(g.Cooldown/time.Second),
			queue, int64(starve/time.Second), string(blackout), g.Timezone, g.FileHash); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListGroups returns the groups, by name.
func (s *Store) ListGroups(ctx context.Context) ([]*Group, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+groupColumns+` FROM groups ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var groups []*Group
	for rows.Next() {
		g, err := scanGroup(rows)
		if err != nil {
			return nil, err
		}
		groups = append(groups, g)
	}
	return groups, rows.Err()
}

// GetGroup returns a group by name.
func (s *Store) GetGroup(ctx context.Context, name string) (*Group, error) {
	return scanGroup(s.db.QueryRowContext(ctx, `SELECT `+groupColumns+` FROM groups WHERE name=?`, name))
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

// GroupActivity is when a run of the jobs of a group last started and last
// ended. A zero time means none did.
type GroupActivity struct {
	LastStart time.Time
	LastEnd   time.Time
}

// GroupActivities returns the activity of each group from the runs of its
// jobs, for a scheduler that starts and does not know it yet. Runs that never
// started a process are left out: the queued and skipped ones, and those
// aborted before they started.
func (s *Store) GroupActivities(ctx context.Context) (map[string]GroupActivity, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.value, MAX(r.started_at), MAX(r.finished_at)
		FROM runs r JOIN jobs j ON j.id = r.job_id, json_each(j.groups) g
		WHERE r.status NOT IN (?, ?, ?) AND NOT (r.status IN (?, ?) AND r.error IN (?, ?))
		GROUP BY g.value`,
		StatusQueued, StatusSkipped, StatusPending, StatusAborted, StatusStopped, ErrorAbortedBeforeStart, ErrorCanceledBeforeStart)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]GroupActivity{}
	for rows.Next() {
		var (
			name     string
			start    sql.NullInt64
			finished sql.NullInt64
		)
		if err := rows.Scan(&name, &start, &finished); err != nil {
			return nil, err
		}
		var a GroupActivity
		if start.Valid {
			a.LastStart = time.Unix(start.Int64, 0)
		}
		if finished.Valid {
			a.LastEnd = time.Unix(finished.Int64, 0)
		}
		m[name] = a
	}
	return m, rows.Err()
}
