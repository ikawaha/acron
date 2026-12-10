// Package store keeps the index of the job files and the state of the jobs
// (next run, paused, runs) in SQLite.
//
// The definition of a job lives in its YAML file (see package catalog); the
// jobs table is an index of those files, which can be dropped and rebuilt from
// them. The job_state and runs tables hold what the files cannot tell, and are
// kept even when a file goes away, so that the job gets its history back when
// a file with the same ID comes back.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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

// What a tool denied to a prompt run does to it (Job.OnDenied).
const (
	// OnDeniedWarn records the denied calls on the run and tells of them
	// once, but the run ends as claude says: claude may have done the work
	// another way, or told that it could not. It is the default.
	OnDeniedWarn = "warn"
	// OnDeniedFail fails the run (StatusDenied): the work is not done when
	// a tool is denied.
	OnDeniedFail = "fail"
)

// Run statuses.
const (
	StatusQueued  = "queued"  // due, waiting for slots of its groups
	StatusPending = "pending" // recorded, but the process has not been started yet
	StatusRunning = "running"
	StatusSuccess = "success"
	StatusFailed  = "failed"
	StatusTimeout = "timeout"
	StatusSkipped = "skipped" // not started (previous run still running, or missed with catch_up=skip)
	StatusAborted = "aborted" // the daemon stopped while it was running, or its supervisor ended without telling how it ended
	// StatusStopped is a run stopped from outside on purpose: cancel_job, or a
	// pause that stops it. It tells nothing of how the job does, so the state
	// of the job comes from the run before.
	StatusStopped = "stopped"
	// StatusDenied is a prompt run of a job with on_denied: fail that
	// finished, but a tool it asked for was denied: it did not do all its
	// work. It counts as a failure.
	StatusDenied = "denied"
	// StatusNoItems is a run whose check found nothing to do: the job did
	// not run. Like a skipped run, it does not count in the history or the
	// state of the job.
	StatusNoItems = "no_items"
)

// Run triggers.
const (
	TriggerSchedule = "schedule"
	TriggerCatchUp  = "catchup"
	TriggerManual   = "manual"
	TriggerRetry    = "retry" // a run again of a failed run of the job (see Job.Retry)
	TriggerRerun    = "rerun" // a run again of a past run by hand, with its input
)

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
	QueuedAt   *time.Time // when the run was queued, if it waited for its groups; StartedAt is when it left the queue

	// What a prompt job's result tells; zero for a command job.
	CostUSD     *float64 // total_cost_usd
	Turns       int      // num_turns
	DeniedTools []string // the tools that asked for permission and were denied
	DeniedCalls []string // the calls denied, as Tool(argument): Bash(git fetch origin)
	ErrorKind   string   // why it failed: ErrorTransient, ErrorPermanent or ErrorConfig; empty when it did not, or unknown
	// ToolCalls are the calls of tools the session made; FailedToolCalls,
	// those of them that failed (not the denied ones), of which ToolErrors,
	// not read with the run, are the first ones (see ToolErrors).
	ToolCalls       int
	FailedToolCalls int
	ToolErrors      []ToolError

	// Attempt is 1 for a run, and counts its runs again (TriggerRetry):
	// RetryOf is the first of them, 0 for none. A queued run does not start
	// before NotBefore.
	Attempt   int
	RetryOf   int64
	NotBefore *time.Time

	// Input is what the run gives its process, saved when it starts; a run
	// again or a rerun is queued with the input of the run it repeats. Nil
	// for a run that has not started, or ran before inputs were saved.
	Input *Input
	// RerunOf is the run a rerun repeats; 0 for none.
	RerunOf int64
	// FailedItems are the keys of the items whose process failed, in a run
	// of a process for each item; DoneItems, not saved, those whose process
	// succeeded. A run again or a rerun takes the failed ones only.
	FailedItems []string
	DoneItems   []string
	// OutputTruncated tells that the output was larger than the limit of
	// the log, which kept its beginning and its end.
	OutputTruncated bool
	// OutputPruned tells that the output and the input of the run were
	// dropped: the run is older than the history of its job, kept for its
	// days (Job.HistoryDays) without them.
	OutputPruned bool
	// Missed is how many times of the schedule a late run stands for, the
	// machine asleep or the daemon stopped (catch_up), from MissedSince,
	// the first of them; 0 for a run on time.
	Missed      int
	MissedSince *time.Time
}

// ToolError is a call of a tool that failed in a prompt run: the tool ran,
// or tried to, and told claude of an error (a command that exited non-zero,
// a file not found, a string to replace not found), which claude may have
// got past by itself. A call denied is not one: see Run.DeniedCalls.
type ToolError struct {
	At      time.Time `json:"at"`
	Item    string    `json:"item,omitempty"` // the key of the item whose process made the call, in a run of a process for each item
	Tool    string    `json:"tool"`
	Call    string    `json:"call"`    // Tool(argument), as Run.DeniedCalls
	Message string    `json:"message"` // what the tool told, on one line, cut
}

// Kinds of failures of a run, for a retry to tell which are worth it.
const (
	ErrorTransient = "transient" // may go away by itself: a busy API, the network
	ErrorPermanent = "permanent" // will not: a wrong model, not logged in
	ErrorConfig    = "config"    // the job needs a change: denied tools, too few turns
)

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

// Open opens (and creates, when missing) the database at path.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	st := &Store{db: db}
	if err := st.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return st, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Ping tells whether the database answers a query.
func (s *Store) Ping(ctx context.Context) error {
	var n int
	return s.db.QueryRowContext(ctx, `SELECT 1`).Scan(&n)
}

type scanner interface{ Scan(dest ...any) error }

const runColumns = `id, job_id, trigger, status, started_at, finished_at, exit_code, error, log_path, queued_at,
	cost_usd, num_turns, denied_tools, denied_calls, error_kind, attempt, retry_of, not_before, input, rerun_of, failed_items, output_truncated, missed, missed_since, output_pruned,
	tool_calls, failed_tool_calls`

func scanRun(row scanner) (*Run, error) {
	var (
		r        Run
		started  int64
		finished sql.NullInt64
		code     sql.NullInt64
		queued   sql.NullInt64
		cost     sql.NullFloat64
		denied   string
		calls    string
		retryOf  sql.NullInt64
		notBef   sql.NullInt64
		input    sql.NullString
		rerunOf  sql.NullInt64
		failed   string
		since    sql.NullInt64
	)
	err := row.Scan(&r.ID, &r.JobID, &r.Trigger, &r.Status, &started, &finished, &code, &r.Error, &r.LogPath, &queued,
		&cost, &r.Turns, &denied, &calls, &r.ErrorKind, &r.Attempt, &retryOf, &notBef, &input, &rerunOf, &failed, &r.OutputTruncated, &r.Missed, &since, &r.OutputPruned,
		&r.ToolCalls, &r.FailedToolCalls)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.StartedAt = time.Unix(started, 0)
	r.FinishedAt = fromNull(finished)
	r.QueuedAt = fromNull(queued)
	r.RetryOf = retryOf.Int64
	r.NotBefore = fromNull(notBef)
	r.RerunOf = rerunOf.Int64
	r.MissedSince = fromNull(since)
	if err := json.Unmarshal([]byte(failed), &r.FailedItems); err != nil {
		return nil, fmt.Errorf("run %d: failed_items: %w", r.ID, err)
	}
	if input.Valid {
		if err := json.Unmarshal([]byte(input.String), &r.Input); err != nil {
			return nil, fmt.Errorf("run %d: input: %w", r.ID, err)
		}
	}
	if cost.Valid {
		r.CostUSD = &cost.Float64
	}
	if err := json.Unmarshal([]byte(denied), &r.DeniedTools); err != nil {
		return nil, fmt.Errorf("run %d: denied_tools: %w", r.ID, err)
	}
	if err := json.Unmarshal([]byte(calls), &r.DeniedCalls); err != nil {
		return nil, fmt.Errorf("run %d: denied_calls: %w", r.ID, err)
	}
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
	q := `UPDATE job_state SET next_run_at=? WHERE id=?`
	if next == nil {
		q = `UPDATE job_state SET next_run_at=?, enabled=0 WHERE id=?`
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
	if r.Attempt < 1 {
		r.Attempt = 1
	}
	input, err := inputJSON(r.Input)
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `INSERT INTO runs (job_id, trigger, status, started_at, finished_at, exit_code,
		error, log_path, queued_at, attempt, retry_of, not_before, input, rerun_of, missed, missed_since) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.JobID, r.Trigger, r.Status, r.StartedAt.Unix(), toNull(r.FinishedAt), code, r.Error, r.LogPath, toNull(r.QueuedAt),
		r.Attempt, nullID(r.RetryOf), toNull(r.NotBefore), input, nullID(r.RerunOf), r.Missed, toNull(r.MissedSince))
	if err != nil {
		return err
	}
	if r.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	return countResult(ctx, db, r)
}

// countResult keeps the failures in a row of the job of a finished run: a
// success resets them, a failure adds one, and other runs leave them.
func countResult(ctx context.Context, db execer, r *Run) error {
	var q string
	switch {
	case r.Status == StatusSuccess:
		q = `UPDATE job_state SET failures=0 WHERE id=?`
	case r.Failed():
		q = `UPDATE job_state SET failures=failures+1 WHERE id=?`
	default:
		return nil
	}
	_, err := db.ExecContext(ctx, q, r.JobID)
	return err
}

// FinishRun records the result of a run.
func (s *Store) FinishRun(ctx context.Context, r *Run) error {
	var code any
	if r.ExitCode != nil {
		code = *r.ExitCode
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	denied, err := json.Marshal(nonNil(r.DeniedTools))
	if err != nil {
		return err
	}
	calls, err := json.Marshal(nonNil(r.DeniedCalls))
	if err != nil {
		return err
	}
	var cost any
	if r.CostUSD != nil {
		cost = *r.CostUSD
	}
	failed, err := json.Marshal(r.FailedItems) // null for none
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET status=?, finished_at=?, exit_code=?, error=?, log_path=?,
		cost_usd=?, num_turns=?, denied_tools=?, denied_calls=?, error_kind=?, failed_items=?, output_truncated=?,
		tool_calls=?, failed_tool_calls=? WHERE id=?`, r.Status, toNull(r.FinishedAt), code, r.Error, r.LogPath,
		cost, r.Turns, string(denied), string(calls), r.ErrorKind, string(failed), r.OutputTruncated,
		r.ToolCalls, r.FailedToolCalls, r.ID); err != nil {
		return err
	}
	if err := saveToolErrors(ctx, tx, r); err != nil {
		return err
	}
	if err := countResult(ctx, tx, r); err != nil {
		return err
	}
	return tx.Commit()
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

// PageRuns returns a page of the runs of a job, newest first: at most limit
// runs older than the run before (0 for the newest), in one of statuses
// (any for none), with the number of runs in those statuses on all pages.
func (s *Store) PageRuns(ctx context.Context, jobID int64, statuses []string, before int64, limit int) ([]*Run, int, error) {
	cond, args := "job_id=?", []any{jobID}
	if len(statuses) > 0 {
		cond += " AND status IN (?" + strings.Repeat(",?", len(statuses)-1) + ")"
		for _, st := range statuses {
			args = append(args, st)
		}
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if before > 0 {
		cond += " AND id<?"
		args = append(args, before)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs WHERE `+cond+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var runs []*Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, 0, err
		}
		runs = append(runs, r)
	}
	return runs, total, rows.Err()
}

// Durations returns how long the latest successful runs of a job took, from
// start to end, newest first, up to n.
func (s *Store) Durations(ctx context.Context, jobID int64, n int) ([]time.Duration, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT finished_at - started_at FROM runs
		WHERE job_id=? AND status=? AND finished_at IS NOT NULL ORDER BY id DESC LIMIT ?`, jobID, StatusSuccess, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ds []time.Duration
	for rows.Next() {
		var sec int64
		if err := rows.Scan(&sec); err != nil {
			return nil, err
		}
		ds = append(ds, time.Duration(max(sec, 0))*time.Second)
	}
	return ds, rows.Err()
}

// AllDurations is Durations for every job, by job ID; a job without a
// successful run is not in it. It looks up the runs job by job, by the
// index on job_id and id, as RunSummaries does.
func (s *Store) AllDurations(ctx context.Context, n int) (map[int64][]time.Duration, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT job_id, finished_at - started_at FROM runs WHERE id IN (SELECT r.id FROM job_state j JOIN runs r ON r.id IN
		(SELECT id FROM runs WHERE job_id=j.id AND status=? AND finished_at IS NOT NULL ORDER BY id DESC LIMIT ?))
		ORDER BY job_id, id DESC`, StatusSuccess, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[int64][]time.Duration{}
	for rows.Next() {
		var id, sec int64
		if err := rows.Scan(&id, &sec); err != nil {
			return nil, err
		}
		m[id] = append(m[id], time.Duration(max(sec, 0))*time.Second)
	}
	return m, rows.Err()
}

// LastRuns returns the latest run of each job that was not skipped and is
// not queued, by job ID.
func (s *Store) LastRuns(ctx context.Context) (map[int64]*Run, error) {
	return s.lastRuns(ctx, StatusSkipped, StatusQueued, StatusNoItems)
}

// LastRun is LastRuns for one job; nil when it has none.
func (s *Store) LastRun(ctx context.Context, jobID int64) (*Run, error) {
	return s.lastRun(ctx, jobID, StatusSkipped, StatusQueued, StatusNoItems)
}

// LastSettledRuns is LastRuns without the runs aborted: the daemon stopped
// while they ran, which tells nothing of their jobs. The state of a job that
// runs again follows from it.
func (s *Store) LastSettledRuns(ctx context.Context) (map[int64]*Run, error) {
	return s.lastRuns(ctx, StatusSkipped, StatusQueued, StatusNoItems, StatusAborted)
}

// LastSettledRun is LastSettledRuns for one job; nil when it has none.
func (s *Store) LastSettledRun(ctx context.Context, jobID int64) (*Run, error) {
	return s.lastRun(ctx, jobID, StatusSkipped, StatusQueued, StatusNoItems, StatusAborted)
}

// lastRuns returns the latest run of each job not in one of the statuses
// left out, by job ID.
func (s *Store) lastRuns(ctx context.Context, out ...string) (map[int64]*Run, error) {
	// Job by job, by the index on job_id and id (see runSummaries).
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id IN (SELECT
		(SELECT id FROM runs WHERE job_id=j.id AND status NOT IN (`+placeholders(len(out))+`) ORDER BY id DESC LIMIT 1) FROM job_state j)`,
		anys(out)...)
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

// placeholders is n placeholders of SQL, for a list after IN.
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// anys is the values of vs, for the arguments of a query.
func anys(vs []string) []any {
	res := make([]any, len(vs))
	for i, v := range vs {
		res[i] = v
	}
	return res
}

// lastRun is lastRuns for one job; nil when it has none.
func (s *Store) lastRun(ctx context.Context, jobID int64, out ...string) (*Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs
		WHERE job_id=? AND status NOT IN (`+placeholders(len(out))+`) ORDER BY id DESC LIMIT 1`, append([]any{jobID}, anys(out)...)...))
	if errors.Is(err, ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// QueuedRuns returns the runs waiting for their groups, oldest first.
func (s *Store) QueuedRuns(ctx context.Context) ([]*Run, error) {
	return s.runsWithStatus(ctx, StatusQueued)
}

// RunsBetween returns the runs of all jobs that overlap from to to: queued
// or started before to, and not finished before from (still running or
// waiting), oldest first.
func (s *Store) RunsBetween(ctx context.Context, from, to time.Time) ([]*Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs
		WHERE COALESCE(queued_at, started_at) < ? AND (finished_at IS NULL OR finished_at >= ?) ORDER BY id`,
		to.Unix(), from.Unix())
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

// RunningRuns returns the runs whose process runs, oldest first.
func (s *Store) RunningRuns(ctx context.Context) ([]*Run, error) {
	return s.runsWithStatus(ctx, StatusRunning)
}

func (s *Store) runsWithStatus(ctx context.Context, status string) ([]*Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs WHERE status=? ORDER BY id`, status)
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

// ErrNotQueued is returned when a run to take out of the queue is no longer
// in it, e.g. it was canceled meanwhile.
var ErrNotQueued = errors.New("the run is not queued")

// StartQueuedRun takes a run out of the queue to start it: it becomes pending,
// started at the given time, with its input (r.Input).
func (s *Store) StartQueuedRun(ctx context.Context, r *Run, at time.Time) error {
	input, err := inputJSON(r.Input)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET status=?, started_at=?, input=? WHERE id=? AND status=?`,
		StatusPending, at.Unix(), input, r.ID, StatusQueued)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotQueued
	}
	r.Status, r.StartedAt = StatusPending, time.Unix(at.Unix(), 0)
	return nil
}

// DropQueuedRun takes a run out of the queue without running it, as skipped
// or aborted, with the reason.
func (s *Store) DropQueuedRun(ctx context.Context, id int64, status, reason string) error {
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET status=?, started_at=?, finished_at=?, error=? WHERE id=? AND status=?`,
		status, now, now, reason, id, StatusQueued)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotQueued
	}
	return nil
}

// Errors of runs that AbortRunning closes. A run aborted before it started had
// no side effects, so it is safe to run again.
const (
	ErrorAbortedBeforeStart  = "daemon stopped before the run started"
	ErrorAbortedWhileRunning = "daemon stopped while running"
	// ErrorCanceledBeforeStart is the error of a queued run that was canceled.
	ErrorCanceledBeforeStart = "canceled before it started"
)

// AbortRunning tidies up the runs a stopped daemon left. A run left pending
// did nothing: it goes back to the queue, to run now. A run left running may
// have done some of its work: it is aborted, and returned, for the caller to
// run again if its job says so.
func (s *Store) AbortRunning(ctx context.Context) (requeued int64, aborted []*Run, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	res, err := tx.ExecContext(ctx, `UPDATE runs SET status=?, queued_at=COALESCE(queued_at, started_at) WHERE status=?`,
		StatusQueued, StatusPending)
	if err != nil {
		return 0, nil, err
	}
	if requeued, err = res.RowsAffected(); err != nil {
		return 0, nil, err
	}
	rows, err := tx.QueryContext(ctx, `UPDATE runs SET status=?, finished_at=?, error=? WHERE status=? RETURNING `+runColumns,
		StatusAborted, now, ErrorAbortedWhileRunning, StatusRunning)
	if err != nil {
		return 0, nil, err
	}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			rows.Close()
			return 0, nil, err
		}
		aborted = append(aborted, r)
	}
	if err := rows.Close(); err != nil {
		return 0, nil, err
	}
	return requeued, aborted, tx.Commit()
}

// RequeuePending puts back in the queue the runs a stopped daemon left
// pending: they did nothing yet, and run now. It returns how many.
func (s *Store) RequeuePending(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET status=?, queued_at=COALESCE(queued_at, started_at) WHERE status=?`,
		StatusQueued, StatusPending)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// AbortRun records a run a stopped daemon left running (see RunningRuns) as
// aborted, with why (ErrorAbortedWhileRunning, mostly), and returns it;
// ErrNotFound when it is not running any more.
func (s *Store) AbortRun(ctx context.Context, id int64, why string) (*Run, error) {
	return scanRun(s.db.QueryRowContext(ctx, `UPDATE runs SET status=?, finished_at=?, error=? WHERE id=? AND status=? RETURNING `+runColumns,
		StatusAborted, time.Now().Unix(), why, id, StatusRunning))
}

// SetRunInput saves the input of a run, such as the items its check found.
func (s *Store) SetRunInput(ctx context.Context, id int64, in *Input) error {
	input, err := inputJSON(in)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE runs SET input=? WHERE id=?`, input, id)
	return err
}

// inputJSON is the input of a run as the database keeps it: NULL for none.
func inputJSON(in *Input) (any, error) {
	if in == nil {
		return nil, nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return string(b), nil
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
