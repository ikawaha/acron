// Package store persists jobs and their runs in SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // SQLite driver (pure Go)
)

// ErrNotFound is returned when a job or run does not exist.
var ErrNotFound = errors.New("not found")

// Job kinds.
const (
	KindPrompt  = "prompt"  // run a prompt with `claude -p`
	KindCommand = "command" // run a shell command
)

// Catch-up policies: what to do with runs missed while the machine slept or the daemon was down.
const (
	CatchUpOnce = "once" // run once on recovery
	CatchUpSkip = "skip" // skip the missed runs
)

// Run statuses.
const (
	StatusPending = "pending" // recorded, but the process has not been started yet
	StatusRunning = "running"
	StatusSuccess = "success"
	StatusFailed  = "failed"
	StatusTimeout = "timeout"
	StatusSkipped = "skipped" // not started (previous run still running, or missed with catch_up=skip)
	StatusAborted = "aborted" // the daemon stopped while it was running
)

// Run triggers.
const (
	TriggerSchedule = "schedule"
	TriggerCatchUp  = "catchup"
	TriggerManual   = "manual"
)

// Job is a scheduled task.
type Job struct {
	ID             int64
	Name           string
	Description    string
	Schedule       string
	Kind           string
	Prompt         string
	Command        string
	Workdir        string
	AllowedTools   []string
	PermissionMode string
	Model          string
	TimeoutSec     int
	CatchUp        string
	Enabled        bool
	NextRunAt      *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Run is one execution of a job.
type Run struct {
	ID         int64
	JobID      int64
	Trigger    string
	Status     string
	StartedAt  time.Time
	FinishedAt *time.Time
	ExitCode   *int
	Error      string
	LogPath    string
}

// Duration is how long the run took, or has taken so far.
func (r *Run) Duration(now time.Time) time.Duration {
	if r.FinishedAt != nil {
		return r.FinishedAt.Sub(r.StartedAt)
	}
	return now.Sub(r.StartedAt)
}

// Store is the SQLite-backed store.
type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS jobs (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	name            TEXT NOT NULL UNIQUE,
	description     TEXT NOT NULL DEFAULT '',
	schedule        TEXT NOT NULL,
	kind            TEXT NOT NULL,
	prompt          TEXT NOT NULL DEFAULT '',
	command         TEXT NOT NULL DEFAULT '',
	workdir         TEXT NOT NULL DEFAULT '',
	allowed_tools   TEXT NOT NULL DEFAULT '[]',
	permission_mode TEXT NOT NULL DEFAULT '',
	model           TEXT NOT NULL DEFAULT '',
	timeout_sec     INTEGER NOT NULL,
	catch_up        TEXT NOT NULL,
	enabled         INTEGER NOT NULL DEFAULT 1,
	next_run_at     INTEGER,
	created_at      INTEGER NOT NULL,
	updated_at      INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS runs (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	job_id      INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
	trigger     TEXT NOT NULL,
	status      TEXT NOT NULL,
	started_at  INTEGER NOT NULL,
	finished_at INTEGER,
	exit_code   INTEGER,
	error       TEXT NOT NULL DEFAULT '',
	log_path    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS runs_job_id ON runs(job_id, id DESC);
`

// Open opens (and creates, when missing) the database at path.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

const jobColumns = `id, name, description, schedule, kind, prompt, command, workdir, allowed_tools,
	permission_mode, model, timeout_sec, catch_up, enabled, next_run_at, created_at, updated_at`

type scanner interface{ Scan(dest ...any) error }

func scanJob(row scanner) (*Job, error) {
	var (
		j       Job
		tools   string
		enabled int
		next    sql.NullInt64
		created int64
		updated int64
	)
	err := row.Scan(&j.ID, &j.Name, &j.Description, &j.Schedule, &j.Kind, &j.Prompt, &j.Command, &j.Workdir,
		&tools, &j.PermissionMode, &j.Model, &j.TimeoutSec, &j.CatchUp, &enabled, &next, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(tools), &j.AllowedTools); err != nil {
		return nil, fmt.Errorf("job %s: allowed_tools: %w", j.Name, err)
	}
	j.Enabled = enabled != 0
	j.NextRunAt = fromNull(next)
	j.CreatedAt = time.Unix(created, 0)
	j.UpdatedAt = time.Unix(updated, 0)
	return &j, nil
}

// CreateJob inserts a job and sets its ID and timestamps.
func (s *Store) CreateJob(ctx context.Context, j *Job) error {
	tools, err := json.Marshal(nonNil(j.AllowedTools))
	if err != nil {
		return err
	}
	now := time.Now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO jobs (name, description, schedule, kind, prompt, command, workdir,
		allowed_tools, permission_mode, model, timeout_sec, catch_up, enabled, next_run_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.Name, j.Description, j.Schedule, j.Kind, j.Prompt, j.Command, j.Workdir, string(tools),
		j.PermissionMode, j.Model, j.TimeoutSec, j.CatchUp, boolInt(j.Enabled), toNull(j.NextRunAt), now.Unix(), now.Unix())
	if err != nil {
		return err
	}
	j.ID, err = res.LastInsertId()
	j.CreatedAt = time.Unix(now.Unix(), 0)
	j.UpdatedAt = j.CreatedAt
	return err
}

// UpdateJob saves every field of the job.
func (s *Store) UpdateJob(ctx context.Context, j *Job) error {
	tools, err := json.Marshal(nonNil(j.AllowedTools))
	if err != nil {
		return err
	}
	now := time.Now()
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET name=?, description=?, schedule=?, kind=?, prompt=?, command=?,
		workdir=?, allowed_tools=?, permission_mode=?, model=?, timeout_sec=?, catch_up=?, enabled=?, next_run_at=?,
		updated_at=? WHERE id=?`,
		j.Name, j.Description, j.Schedule, j.Kind, j.Prompt, j.Command, j.Workdir, string(tools), j.PermissionMode,
		j.Model, j.TimeoutSec, j.CatchUp, boolInt(j.Enabled), toNull(j.NextRunAt), now.Unix(), j.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	j.UpdatedAt = time.Unix(now.Unix(), 0)
	return nil
}

// SetNextRun updates only the next run time of a job.
func (s *Store) SetNextRun(ctx context.Context, id int64, next *time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET next_run_at=? WHERE id=?`, toNull(next), id)
	return err
}

// DeleteJob deletes a job and its runs.
func (s *Store) DeleteJob(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM jobs WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetJob returns a job by ID.
func (s *Store) GetJob(ctx context.Context, id int64) (*Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
}

// GetJobByName returns a job by name.
func (s *Store) GetJobByName(ctx context.Context, name string) (*Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE name=?`, name))
}

// ListJobs returns all jobs ordered by name.
func (s *Store) ListJobs(ctx context.Context) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

const runColumns = `id, job_id, trigger, status, started_at, finished_at, exit_code, error, log_path`

func scanRun(row scanner) (*Run, error) {
	var (
		r        Run
		started  int64
		finished sql.NullInt64
		code     sql.NullInt64
	)
	err := row.Scan(&r.ID, &r.JobID, &r.Trigger, &r.Status, &started, &finished, &code, &r.Error, &r.LogPath)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.StartedAt = time.Unix(started, 0)
	r.FinishedAt = fromNull(finished)
	if code.Valid {
		c := int(code.Int64)
		r.ExitCode = &c
	}
	return &r, nil
}

// CreateRun inserts a run and sets its ID.
func (s *Store) CreateRun(ctx context.Context, r *Run) error {
	return s.insertRun(ctx, s.db, r)
}

// CreateRunAndAdvance inserts a run and moves the next run time of its job
// to next, in one transaction. The scheduler uses it so that a scheduled
// time is never consumed without a run recorded for it: if either fails,
// neither happens and the time stays due. A nil next means the schedule has
// no more runs (once): the job is paused, and kept with its runs.
func (s *Store) CreateRunAndAdvance(ctx context.Context, r *Run, next *time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := `UPDATE jobs SET next_run_at=? WHERE id=?`
	if next == nil {
		q = `UPDATE jobs SET next_run_at=?, enabled=0 WHERE id=?`
	}
	if _, err := tx.ExecContext(ctx, q, toNull(next), r.JobID); err != nil {
		return err
	}
	if err := s.insertRun(ctx, tx, r); err != nil {
		return err
	}
	return tx.Commit()
}

// SetRunStatus changes only the status of a run.
func (s *Store) SetRunStatus(ctx context.Context, id int64, status string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET status=? WHERE id=?`, status, id)
	return err
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Store) insertRun(ctx context.Context, db execer, r *Run) error {
	var code any
	if r.ExitCode != nil {
		code = *r.ExitCode
	}
	res, err := db.ExecContext(ctx, `INSERT INTO runs (job_id, trigger, status, started_at, finished_at, exit_code,
		error, log_path) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		r.JobID, r.Trigger, r.Status, r.StartedAt.Unix(), toNull(r.FinishedAt), code, r.Error, r.LogPath)
	if err != nil {
		return err
	}
	r.ID, err = res.LastInsertId()
	return err
}

// FinishRun records the result of a run.
func (s *Store) FinishRun(ctx context.Context, r *Run) error {
	var code any
	if r.ExitCode != nil {
		code = *r.ExitCode
	}
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET status=?, finished_at=?, exit_code=?, error=?, log_path=?
		WHERE id=?`, r.Status, toNull(r.FinishedAt), code, r.Error, r.LogPath, r.ID)
	return err
}

// GetRun returns a run by ID.
func (s *Store) GetRun(ctx context.Context, id int64) (*Run, error) {
	return scanRun(s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id=?`, id))
}

// ListRuns returns the latest runs of a job, newest first.
func (s *Store) ListRuns(ctx context.Context, jobID int64, limit int) ([]*Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs WHERE job_id=? ORDER BY id DESC LIMIT ?`,
		jobID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []*Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// LastRuns returns the latest run of each job, keyed by job ID.
func (s *Store) LastRuns(ctx context.Context) (map[int64]*Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs
		WHERE id IN (SELECT MAX(id) FROM runs GROUP BY job_id)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[int64]*Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		m[r.JobID] = r
	}
	return m, rows.Err()
}

// Errors of runs that AbortRunning closes. A run aborted before it started had
// no side effects, so it is safe to run again.
const (
	ErrorAbortedBeforeStart  = "daemon stopped before the run started"
	ErrorAbortedWhileRunning = "daemon stopped while running"
)

// AbortRunning marks runs left pending or running (the daemon stopped) as aborted.
func (s *Store) AbortRunning(ctx context.Context) (int64, error) {
	now := time.Now().Unix()
	var n int64
	for status, msg := range map[string]string{StatusPending: ErrorAbortedBeforeStart, StatusRunning: ErrorAbortedWhileRunning} {
		res, err := s.db.ExecContext(ctx, `UPDATE runs SET status=?, finished_at=?, error=? WHERE status=?`,
			StatusAborted, now, msg, status)
		if err != nil {
			return n, err
		}
		c, err := res.RowsAffected()
		if err != nil {
			return n, err
		}
		n += c
	}
	return n, nil
}

// PruneRuns deletes all but the newest keep runs of a job and returns the log paths of the deleted runs.
func (s *Store) PruneRuns(ctx context.Context, jobID int64, keep int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, log_path FROM runs WHERE job_id=? ORDER BY id DESC LIMIT -1 OFFSET ?`,
		jobID, keep)
	if err != nil {
		return nil, err
	}
	var (
		ids   []int64
		paths []string
	)
	for rows.Next() {
		var (
			id int64
			p  string
		)
		if err := rows.Scan(&id, &p); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
		if p != "" {
			paths = append(paths, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM runs WHERE id=?`, id); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

func toNull(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Unix()
}

func fromNull(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(v.Int64, 0)
	return &t
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
