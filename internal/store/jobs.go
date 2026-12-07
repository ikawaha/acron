package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
)

// Job is a scheduled task: its definition, from its file, with its state.
type Job struct {
	ID             int64
	Name           string
	Description    string
	Schedule       schedule.Spec // normalized
	ScheduleSource string        // the schedule as the file writes it, when it is a string such as "0 9 * * *"
	Kind           string
	Prompt         string
	Command        string
	Workdir        string
	AllowedTools   []string
	// DisallowedTools are denied to a prompt job (--disallowedTools). Tools,
	// when not nil, are the only built-in tools it has (--tools); empty for
	// none. A nil Tools leaves the default set.
	DisallowedTools []string
	Tools           []string
	Quiet           bool   // do not tell of its failures (the file says notify: false)
	NotifyCommand   string // runs on its events, instead of the notify.command of config.yaml
	// NotifyOn are the runs it tells of besides its failures: EventStarted
	// when a run starts, EventFinished when it ends.
	NotifyOn []string
	// OnDenied is what a tool denied to a prompt run does to it: OnDeniedWarn
	// (or empty) records the denied calls on the run and tells of them once,
	// but the run ends as claude says; OnDeniedFail fails the run.
	OnDenied       string
	Retry          *Retry   // runs it again when a run fails; nil for never
	Blackout       []string // windows in which no run of it starts, in the time zone of its schedule
	Check          *Check   // finds what to do before a run; nil for none
	Sandbox        *Sandbox // a prompt job runs its commands in the sandbox of Claude Code; nil for none
	PermissionMode string
	Model          string
	TimeoutSec     int
	CatchUp        string
	Groups         []string      // the groups the job takes slots of
	Tags           []string      // labels to find the job by
	Weight         int           // the number of slots it takes in each of its groups
	MaxWait        time.Duration // how long a run may wait in the queue; 0 for no limit
	Interruptible  bool          // a pause may stop its running run
	StopGrace      time.Duration // how long a stopped run has from SIGTERM to SIGKILL; 0 for DefaultStopGrace
	Spread         time.Duration // its runs come up to this much after the times of its schedule (see Offset); 0 for none
	History        int           // runs to keep; 0 for the default of acron
	HistoryDays    int           // days to keep the runs older than History, without their output; 0 for the default of acron
	FileHash       string        // SHA-256 of the content of the file, as indexed: the version of the definition

	// State, which the file does not hold.
	Enabled   bool
	NextRunAt *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time // when the definition last changed
	// Ack is the failed run of the job a person acknowledged, so that the job
	// is not to see to while that run is its latest; nil when none was.
	Ack *Ack
}

// Ack is the word of a person that a failed run of a job was seen to.
type Ack struct {
	Run  int64     // the failed run, the latest of the job when acknowledged
	At   time.Time // when it was acknowledged
	By   string    // who acknowledged it, as the audit names them (kind:name)
	Note string    // what was done about it, as given; empty for nothing
}

// Retry is how a job runs again a run that failed.
type Retry struct {
	MaxAttempts int           `json:"max_attempts"` // runs in all, the first one too
	Backoff     time.Duration `json:"backoff"`      // the wait before the second; it doubles after each, up to MaxBackoff
	On          []string      `json:"on"`           // the statuses to run again: StatusFailed, StatusTimeout, StatusAborted
}

// Defaults and limits of Retry.
const (
	DefaultRetryAttempts = 3
	DefaultRetryBackoff  = time.Minute
	MaxBackoff           = 30 * time.Minute
)

// DefaultRetryOn is what a retry runs again unless it says otherwise.
var DefaultRetryOn = []string{StatusFailed}

// RunsAgain reports whether the retry runs again a run that ended so: of its
// statuses, and not a failure another run cannot fix (a permanent one, or
// one of the settings of the job). A denied run is not one of the statuses
// it takes.
func (r *Retry) RunsAgain(run *Run) bool {
	if r == nil || run.Attempt >= r.MaxAttempts {
		return false
	}
	if run.ErrorKind == ErrorPermanent || run.ErrorKind == ErrorConfig {
		return false
	}
	for _, s := range r.On {
		if s == run.Status {
			return true
		}
	}
	return false
}

// Wait is how long the retry waits after attempt n (1 for the first run)
// before the next: Backoff, doubling after each attempt, up to MaxBackoff.
func (r *Retry) Wait(n int) time.Duration {
	d := r.Backoff
	for i := 1; i < n && d < MaxBackoff; i++ {
		d *= 2
	}
	return min(d, MaxBackoff)
}

// File identifies the content of a job file, to tell whether it changed
// since it was indexed.
type File struct {
	Path    string // relative to the jobs directory
	Hash    string // SHA-256 of the content, hex
	Size    int64
	ModTime int64 // Unix nanoseconds
}

// IndexedFile is a job file as the index last saw it.
type IndexedFile struct {
	ID   int64
	Name string
	File
}

const jobColumns = `j.id, j.name, j.description, j.schedule, j.schedule_source, j.kind, j.prompt, j.command, j.workdir, j.allowed_tools,
	j.permission_mode, j.model, j.timeout_sec, j.catch_up, j.groups, j.tags, j.weight, j.max_wait_sec, j.interruptible, j.stop_grace_sec, j.spread_sec, j.history, j.disallowed_tools, j.tools, j.notify, j.notify_command, j.retry, j.blackout, j.check_spec, j.sandbox, j.history_days, j.notify_on, j.on_denied, j.file_hash, st.enabled, st.next_run_at, st.created_at, j.updated_at,
	st.ack_run, st.ack_at, st.ack_by, st.ack_note`

const jobsFrom = ` FROM jobs j JOIN job_state st ON st.id = j.id`

func scanJob(row scanner) (*Job, error) {
	var (
		j          Job
		tools      string
		groups     string
		tags       string
		maxWait    int64
		grace      int64
		spread     int64
		disallowed string
		tools2     string
		notify     int
		retry      string
		blackout   string
		check      string
		sandbox    string
		notifyOn   string
		intr       int
		sched      string
		enabled    int
		next       sql.NullInt64
		created    int64
		updated    int64
		ackRun     sql.NullInt64
		ackAt      sql.NullInt64
		ackBy      string
		ackNote    string
	)
	err := row.Scan(&j.ID, &j.Name, &j.Description, &sched, &j.ScheduleSource, &j.Kind, &j.Prompt, &j.Command, &j.Workdir,
		&tools, &j.PermissionMode, &j.Model, &j.TimeoutSec, &j.CatchUp, &groups, &tags, &j.Weight, &maxWait, &intr, &grace, &spread, &j.History, &disallowed, &tools2, &notify, &j.NotifyCommand, &retry, &blackout, &check, &sandbox, &j.HistoryDays, &notifyOn, &j.OnDenied, &j.FileHash, &enabled, &next, &created, &updated,
		&ackRun, &ackAt, &ackBy, &ackNote)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if j.Schedule, err = scanSchedule(sched, &j.ScheduleSource); err != nil {
		return nil, fmt.Errorf("job %s: schedule: %w", j.Name, err)
	}
	if err := json.Unmarshal([]byte(groups), &j.Groups); err != nil {
		return nil, fmt.Errorf("job %s: groups: %w", j.Name, err)
	}
	j.MaxWait = time.Duration(maxWait) * time.Second
	j.Interruptible = intr != 0
	j.StopGrace = time.Duration(grace) * time.Second
	j.Spread = time.Duration(spread) * time.Second
	if err := json.Unmarshal([]byte(tags), &j.Tags); err != nil {
		return nil, fmt.Errorf("job %s: tags: %w", j.Name, err)
	}
	if err := json.Unmarshal([]byte(tools), &j.AllowedTools); err != nil {
		return nil, fmt.Errorf("job %s: allowed_tools: %w", j.Name, err)
	}
	if err := json.Unmarshal([]byte(disallowed), &j.DisallowedTools); err != nil {
		return nil, fmt.Errorf("job %s: disallowed_tools: %w", j.Name, err)
	}
	j.Quiet = notify == 0
	if notifyOn != "" {
		if err := json.Unmarshal([]byte(notifyOn), &j.NotifyOn); err != nil {
			return nil, fmt.Errorf("job %s: notify_on: %w", j.Name, err)
		}
	}
	if err := json.Unmarshal([]byte(retry), &j.Retry); err != nil { // null for nil
		return nil, fmt.Errorf("job %s: retry: %w", j.Name, err)
	}
	if err := json.Unmarshal([]byte(blackout), &j.Blackout); err != nil {
		return nil, fmt.Errorf("job %s: blackout: %w", j.Name, err)
	}
	if err := json.Unmarshal([]byte(check), &j.Check); err != nil { // null for nil
		return nil, fmt.Errorf("job %s: check: %w", j.Name, err)
	}
	if err := json.Unmarshal([]byte(sandbox), &j.Sandbox); err != nil { // null for nil
		return nil, fmt.Errorf("job %s: sandbox: %w", j.Name, err)
	}
	if err := json.Unmarshal([]byte(tools2), &j.Tools); err != nil { // null for nil
		return nil, fmt.Errorf("job %s: tools: %w", j.Name, err)
	}
	j.Enabled = enabled != 0
	j.NextRunAt = fromNull(next)
	j.CreatedAt = time.Unix(created, 0)
	j.UpdatedAt = time.Unix(updated, 0)
	if ackRun.Valid {
		j.Ack = &Ack{Run: ackRun.Int64, At: time.Unix(ackAt.Int64, 0), By: ackBy, Note: ackNote}
	}
	return &j, nil
}

// NewJobID gives out a new job ID, with the state of a paused job that has
// no entry in the index yet. The catalog uses it to write the ID in a file
// before the file is indexed.
func (s *Store) NewJobID(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO job_state (enabled, created_at) VALUES (0, ?)`, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// JobState is the state of a job, which its file does not hold.
type JobState struct {
	Exists    bool // false for an ID that has no state
	Enabled   bool
	NextRunAt *time.Time
}

// GetJobState returns the state of a job, which may have no file.
func (s *Store) GetJobState(ctx context.Context, id int64) (JobState, error) {
	var (
		enabled int
		next    sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `SELECT enabled, next_run_at FROM job_state WHERE id=?`, id).Scan(&enabled, &next)
	if errors.Is(err, sql.ErrNoRows) {
		return JobState{}, nil
	}
	if err != nil {
		return JobState{}, err
	}
	return JobState{Exists: true, Enabled: enabled != 0, NextRunAt: fromNull(next)}, nil
}

// EnsureJobState gives a job ID that came with a file a state, of a paused
// job, unless it has one.
func (s *Store) EnsureJobState(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO job_state (id, enabled, created_at) VALUES (?, 0, ?)`,
		id, time.Now().Unix())
	return err
}

// IndexJob saves the definition of a job, read from its file, in the index.
// The job keeps its state. It replaces the entry of another job with the
// same name (a file whose ID was changed).
func (s *Store) IndexJob(ctx context.Context, j *Job, f File) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := putIndex(ctx, tx, j, f, time.Now()); err != nil {
		return err
	}
	return tx.Commit()
}

func putIndex(ctx context.Context, tx *sql.Tx, j *Job, f File, now time.Time) error {
	tools, err := json.Marshal(nonNil(j.AllowedTools))
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE name=? AND id<>?`, j.Name, j.ID); err != nil {
		return err
	}
	sched, err := json.Marshal(j.Schedule)
	if err != nil {
		return err
	}
	groups, err := json.Marshal(nonNil(j.Groups))
	if err != nil {
		return err
	}
	tags, err := json.Marshal(nonNil(j.Tags))
	if err != nil {
		return err
	}
	disallowed, err := json.Marshal(nonNil(j.DisallowedTools))
	if err != nil {
		return err
	}
	builtin, err := json.Marshal(j.Tools) // null for nil: the default set
	if err != nil {
		return err
	}
	retry, err := json.Marshal(j.Retry) // null for nil
	if err != nil {
		return err
	}
	blackout, err := json.Marshal(nonNil(j.Blackout))
	if err != nil {
		return err
	}
	check, err := json.Marshal(j.Check) // null for nil
	if err != nil {
		return err
	}
	sandbox, err := json.Marshal(j.Sandbox) // null for nil
	if err != nil {
		return err
	}
	var notifyOn []byte // '' for none
	if len(j.NotifyOn) > 0 {
		if notifyOn, err = json.Marshal(j.NotifyOn); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO jobs (id, name, description, schedule, schedule_source, kind,
		prompt, command, workdir, allowed_tools, permission_mode, model, timeout_sec, catch_up, groups, tags, weight, max_wait_sec,
		interruptible, stop_grace_sec, spread_sec, history, disallowed_tools, tools, notify, notify_command, retry, blackout, check_spec, sandbox, history_days, notify_on, on_denied, file_path, file_hash, file_size, file_mtime, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.Name, j.Description, string(sched), j.ScheduleSource, j.Kind, j.Prompt, j.Command, j.Workdir, string(tools),
		j.PermissionMode, j.Model, j.TimeoutSec, j.CatchUp, string(groups), string(tags), max(j.Weight, 1), int64(j.MaxWait/time.Second),
		boolInt(j.Interruptible), int64(j.StopGrace/time.Second), int64(j.Spread/time.Second), j.History,
		string(disallowed), string(builtin), boolInt(!j.Quiet), j.NotifyCommand, string(retry), string(blackout), string(check), string(sandbox), j.HistoryDays, string(notifyOn), j.OnDenied, f.Path, f.Hash, f.Size, f.ModTime, now.Unix())
	if err != nil {
		return err
	}
	j.UpdatedAt = time.Unix(now.Unix(), 0)
	j.FileHash = f.Hash
	return nil
}

// TouchJobFile records that the file of a job changed its size or time but
// not its content, so that it is not read again.
func (s *Store) TouchJobFile(ctx context.Context, id int64, f File) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET file_path=?, file_hash=?, file_size=?, file_mtime=? WHERE id=?`,
		f.Path, f.Hash, f.Size, f.ModTime, id)
	return err
}

// UnindexJob removes a job whose file went away from the index. Its state and
// runs stay, for a file with the same ID that may come back.
func (s *Store) UnindexJob(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM jobs WHERE id=?`, id)
	return err
}

// IndexedFileOf returns the file of an indexed job.
func (s *Store) IndexedFileOf(ctx context.Context, id int64) (IndexedFile, error) {
	var f IndexedFile
	err := s.db.QueryRowContext(ctx, `SELECT id, name, file_path, file_hash, file_size, file_mtime FROM jobs WHERE id=?`,
		id).Scan(&f.ID, &f.Name, &f.Path, &f.Hash, &f.Size, &f.ModTime)
	if errors.Is(err, sql.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

// IndexedFiles returns the files of the indexed jobs.
func (s *Store) IndexedFiles(ctx context.Context) ([]IndexedFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, file_path, file_hash, file_size, file_mtime FROM jobs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var files []IndexedFile
	for rows.Next() {
		var f IndexedFile
		if err := rows.Scan(&f.ID, &f.Name, &f.Path, &f.Hash, &f.Size, &f.ModTime); err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, rows.Err()
}

// SetJobState saves whether a job runs on schedule and when it runs next.
func (s *Store) SetJobState(ctx context.Context, id int64, enabled bool, next *time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE job_state SET enabled=?, next_run_at=? WHERE id=?`,
		boolInt(enabled), toNull(next), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetAck records that a person acknowledged a failed run of a job, or with
// nil, takes the acknowledgement back.
func (s *Store) SetAck(ctx context.Context, id int64, a *Ack) error {
	var err error
	if a == nil {
		_, err = s.db.ExecContext(ctx, `UPDATE job_state SET ack_run=NULL, ack_at=NULL, ack_by='', ack_note='' WHERE id=?`, id)
	} else {
		_, err = s.db.ExecContext(ctx, `UPDATE job_state SET ack_run=?, ack_at=?, ack_by=?, ack_note=? WHERE id=?`,
			a.Run, a.At.Unix(), a.By, a.Note, id)
	}
	return err
}

// SetNextRun updates only the next run time of a job.
func (s *Store) SetNextRun(ctx context.Context, id int64, next *time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE job_state SET next_run_at=? WHERE id=?`, toNull(next), id)
	return err
}

// DeleteJob deletes a job: its state, its runs and its entry in the index.
func (s *Store) DeleteJob(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM job_state WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetJob returns an indexed job by ID.
func (s *Store) GetJob(ctx context.Context, id int64) (*Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+` WHERE j.id=?`, id))
}

// GetJobByName returns an indexed job by name.
func (s *Store) GetJobByName(ctx context.Context, name string) (*Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+` WHERE j.name=?`, name))
}

// ListJobs returns all indexed jobs ordered by name.
func (s *Store) ListJobs(ctx context.Context) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+jobsFrom+` ORDER BY j.name`)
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

// FileError is a job file that could not be read. A job indexed under the
// same name keeps its last good definition.
type FileError struct {
	Name  string // job name, from the file name
	Error string
	At    time.Time
}

// SetFileError records why the file of a job could not be read. A new error,
// or a changed one, is an event (EventFileError).
func (s *Store) SetFileError(ctx context.Context, name, msg string) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO file_errors (name, error, at) VALUES (?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET error=excluded.error, at=excluded.at WHERE error<>excluded.error`,
		name, msg, time.Now().Unix())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	return s.AddEvent(ctx, &Event{Kind: EventFileError, JobName: name, Error: msg})
}

// ClearFileError forgets the error of a file that was read, or went away.
func (s *Store) ClearFileError(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM file_errors WHERE name=?`, name)
	return err
}

// FileErrors returns the files that could not be read, by name.
func (s *Store) FileErrors(ctx context.Context) ([]FileError, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, error, at FROM file_errors ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var errs []FileError
	for rows.Next() {
		var (
			e  FileError
			at int64
		)
		if err := rows.Scan(&e.Name, &e.Error, &at); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0)
		errs = append(errs, e)
	}
	return errs, rows.Err()
}

// scanSchedule reads the schedule column: the JSON of the normalized
// schedule, or, in an index from before version 2 and in legacy_jobs, the
// schedule as a string, which becomes the source when none is given.
func scanSchedule(v string, source *string) (schedule.Spec, error) {
	if strings.HasPrefix(v, "{") {
		var s schedule.Spec
		err := json.Unmarshal([]byte(v), &s)
		return s, err
	}
	if *source == "" {
		*source = v
	}
	return schedule.Parse(v)
}

// Offset is how much the runs of the job come after the times of its
// schedule: a whole number of minutes below Spread, from the name of the
// job, so that it is the same at each run (as H of Jenkins), and jobs of the
// same schedule start at different times. 0 without Spread.
func (j *Job) Offset() time.Duration {
	minutes := int64(j.Spread / time.Minute)
	if minutes <= 1 {
		return 0
	}
	h := fnv.New32a()
	h.Write([]byte(j.Name))
	return time.Duration(int64(h.Sum32())%minutes) * time.Minute
}

// Next is the first run time of the job strictly after t, Offset after a
// time of its schedule; nil when the schedule has no more runs.
func (j *Job) Next(t time.Time) (*time.Time, error) {
	off := j.Offset()
	next, err := schedule.Next(j.Schedule, t.Add(-off))
	if err != nil || next == nil {
		return next, err
	}
	n := next.Add(off)
	return &n, nil
}

// NextN is up to n run times of the job after t, as Next.
func (j *Job) NextN(t time.Time, n int) ([]time.Time, error) {
	off := j.Offset()
	times, err := schedule.NextN(j.Schedule, t.Add(-off), n)
	for i := range times {
		times[i] = times[i].Add(off)
	}
	return times, err
}

// DefaultStopGrace is how long a stopped run has from SIGTERM to SIGKILL,
// unless its job says otherwise.
const DefaultStopGrace = 10 * time.Second

// Grace is how long a stopped run of the job has from SIGTERM to SIGKILL.
func (j *Job) Grace() time.Duration {
	if j.StopGrace > 0 {
		return j.StopGrace
	}
	return DefaultStopGrace
}
