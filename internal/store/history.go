package store

import (
	"context"
	"errors"
	"strings"
	"time"
)

// The runs kept apart from the history of a job, and shown of it.
const (
	DefaultHistory     = 100 // runs kept per job, unless config.yaml or the job says otherwise
	DefaultHistoryDays = 7   // days the older runs are kept, without their output, unless config.yaml or the job says otherwise
	KeepSkipped        = 20  // skipped runs kept per job, apart from its history
	RecentRuns         = 5   // runs shown as the recent ones of a job
)

// Failed reports whether a run counts as a failure of its job: it failed,
// timed out or had a tool denied. Runs stopped on purpose, aborted by the daemon or skipped tell
// nothing of the job.
func (r *Run) Failed() bool {
	return r.Status == StatusFailed || r.Status == StatusTimeout || r.Status == StatusDenied
}

// RunSummary is what the runs of a job tell of it.
type RunSummary struct {
	Recent      []*Run // the latest runs, up to RecentRuns, oldest first; not skipped or queued
	LastSuccess *Run   // the latest run that succeeded; nil when none did
	Failures    int    // runs that failed since the latest success, pruned ones too
}

// RunSummaries returns the summary of the runs of each job, by job ID.
func (s *Store) RunSummaries(ctx context.Context) (map[int64]*RunSummary, error) {
	return s.runSummaries(ctx, "", nil)
}

// JobRunSummary is RunSummaries for one job.
func (s *Store) JobRunSummary(ctx context.Context, jobID int64) (*RunSummary, error) {
	m, err := s.runSummaries(ctx, "AND job_id=?", []any{jobID})
	if err != nil {
		return nil, err
	}
	if sum, ok := m[jobID]; ok {
		return sum, nil
	}
	return &RunSummary{}, nil
}

// runSummaries computes the summaries of the jobs that cond (an AND clause
// on runs, with its args) picks.
func (s *Store) runSummaries(ctx context.Context, cond string, args []any) (map[int64]*RunSummary, error) {
	m := map[int64]*RunSummary{}
	sum := func(id int64) *RunSummary {
		if m[id] == nil {
			m[id] = &RunSummary{}
		}
		return m[id]
	}
	scanRuns := func(q string, qargs []any, add func(*Run)) error {
		rows, err := s.db.QueryContext(ctx, q, qargs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRun(rows)
			if err != nil {
				return err
			}
			add(r)
		}
		return rows.Err()
	}

	err := scanRuns(`SELECT `+runColumns+` FROM (SELECT *, ROW_NUMBER() OVER (PARTITION BY job_id ORDER BY id DESC) AS n
		FROM runs WHERE status NOT IN (?, ?, ?) `+cond+`) WHERE n <= ? ORDER BY job_id, id`,
		append(append([]any{StatusSkipped, StatusQueued, StatusNoItems}, args...), RecentRuns),
		func(r *Run) { sum(r.JobID).Recent = append(sum(r.JobID).Recent, r) })
	if err != nil {
		return nil, err
	}
	err = scanRuns(`SELECT `+runColumns+` FROM runs WHERE id IN
		(SELECT MAX(id) FROM runs WHERE status=? `+cond+` GROUP BY job_id)`,
		append([]any{StatusSuccess}, args...),
		func(r *Run) { sum(r.JobID).LastSuccess = r })
	if err != nil {
		return nil, err
	}
	// The failures in a row are counted as runs finish (countResult): the
	// runs left may not tell them all, once the old ones are pruned.
	fcond := strings.Replace(cond, "job_id", "id", 1)
	rows, err := s.db.QueryContext(ctx, `SELECT id, failures FROM job_state WHERE failures > 0 `+fcond, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		sum(id).Failures = n
	}
	return m, rows.Err()
}

// PruneRuns deletes the old runs of a job and returns the log paths of the
// deleted ones. It keeps the newest keep runs that were not skipped, and
// besides them the latest success and the first failure of the failures in
// a row since (where it began to fail), and the newest KeepSkipped skipped
// runs. Runs not finished yet are kept.
//
// The other runs that started at since or later are kept without their
// output and input (OutputPruned): the record of a run is small, and tells
// the timeline and the history of the job, while the output may be large.
// Their log paths are returned too. A zero since keeps none of them.
func (s *Store) PruneRuns(ctx context.Context, jobID int64, keep int, since time.Time) ([]string, error) {
	if keep < 1 {
		return nil, errors.New("keep at least one run")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, status, log_path, started_at, output_pruned FROM runs WHERE job_id=? ORDER BY id DESC`, jobID)
	if err != nil {
		return nil, err
	}
	type run struct {
		id      int64
		status  string
		path    string
		started int64
		pruned  bool
	}
	var runs []run
	for rows.Next() {
		var r run
		if err := rows.Scan(&r.id, &r.status, &r.path, &r.started, &r.pruned); err != nil {
			rows.Close()
			return nil, err
		}
		runs = append(runs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// The latest success, and the oldest failure after it.
	var lastSuccess, firstFailure int64
	for _, r := range runs {
		if r.status == StatusSuccess {
			lastSuccess = r.id
			break
		}
		if (&Run{Status: r.status}).Failed() {
			firstFailure = r.id
		}
	}

	var (
		paths         []string
		kept, skipped int
	)
	for _, r := range runs {
		switch r.status {
		case StatusQueued, StatusPending, StatusRunning:
			continue
		case StatusSkipped, StatusNoItems:
			if skipped++; skipped <= KeepSkipped {
				continue
			}
		default:
			if kept++; kept <= keep || r.id == lastSuccess || r.id == firstFailure {
				continue
			}
		}
		if !since.IsZero() && r.started >= since.Unix() {
			// Skipped runs have no output to drop.
			if r.pruned || r.status == StatusSkipped || r.status == StatusNoItems {
				continue
			}
			if _, err := s.db.ExecContext(ctx, `UPDATE runs SET output_pruned=1, input=NULL, log_path='' WHERE id=?`, r.id); err != nil {
				return paths, err
			}
			if r.path != "" {
				paths = append(paths, r.path)
			}
			continue
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM runs WHERE id=?`, r.id); err != nil {
			return paths, err
		}
		if r.path != "" {
			paths = append(paths, r.path)
		}
	}
	return paths, nil
}
