package store

import (
	"context"
	"time"
)

// keepUsageHours is how long the hourly counts of the runs of jobs are kept:
// a little longer than the last 7 days they tell.
const keepUsageHours = 8 * 24

// Usage is how often the jobs of a job started, and what they cost, in the
// last 24 hours and 7 days. A run of a process for each item counts each
// process; a run whose check found nothing, or failed, counts none.
type Usage struct {
	Runs24h, Runs7d int
	Cost24h, Cost7d float64
}

// AddUsage counts processes of a job started at t, and their cost.
func (s *Store) AddUsage(ctx context.Context, jobID int64, t time.Time, processes int, cost float64) error {
	hour := t.Unix() / 3600
	if _, err := s.db.ExecContext(ctx, `INSERT INTO usage_hours (job_id, hour, runs, cost_usd) VALUES (?, ?, ?, ?)
		ON CONFLICT(job_id, hour) DO UPDATE SET runs=runs+excluded.runs, cost_usd=cost_usd+excluded.cost_usd`,
		jobID, hour, processes, cost); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM usage_hours WHERE hour < ?`, hour-keepUsageHours)
	return err
}

// Usages returns the usage of each job that ran in the last 7 days before
// now, by job ID.
func (s *Store) Usages(ctx context.Context, now time.Time) (map[int64]Usage, error) {
	hour := now.Unix() / 3600
	rows, err := s.db.QueryContext(ctx, `SELECT job_id,
		SUM(CASE WHEN hour > ? THEN runs ELSE 0 END), SUM(runs),
		SUM(CASE WHEN hour > ? THEN cost_usd ELSE 0 END), SUM(cost_usd)
		FROM usage_hours WHERE hour > ? GROUP BY job_id`, hour-24, hour-24, hour-7*24)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[int64]Usage{}
	for rows.Next() {
		var (
			id int64
			u  Usage
		)
		if err := rows.Scan(&id, &u.Runs24h, &u.Runs7d, &u.Cost24h, &u.Cost7d); err != nil {
			return nil, err
		}
		m[id] = u
	}
	return m, rows.Err()
}
