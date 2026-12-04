package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// Kinds of events: what acron tells the user of.
const (
	EventFailed       = "failed"        // a job began to fail
	EventStillFailing = "still_failing" // a job keeps failing (a reminder)
	EventRecovered    = "recovered"     // a job that failed succeeded
	EventFileError    = "file_error"    // a job or group file cannot be used
	EventBlocked      = "blocked"       // a queued run cannot start until its job or group is fixed
	EventSlow         = "slow"          // a running run takes much longer than the runs of its job usually do
	EventMissed       = "missed"        // jobs missed times of their schedules, the machine asleep or the daemon stopped (one event for them all)
	// EventDenied is a run of a prompt job that ended as claude said, but
	// had tools denied that the run before it had not (on_denied: warn).
	// Error holds the denied calls.
	EventDenied = "denied"

	// The runs a job tells of when its notify_on says so. They are told of
	// (a notification of the OS, the notify command) but not recorded: the
	// runs are, and they would push the failures out of the events.
	EventStarted  = "started"  // a run started its process
	EventFinished = "finished" // a run that started ended, whatever its status
)

// NotifyOn are the events a job may ask to be told of in notify_on.
var NotifyOn = []string{EventStarted, EventFinished}

// KeepEvents is how many events are kept.
const KeepEvents = 1000

// Event is something to tell the user of, numbered in order.
type Event struct {
	ID        int64
	Kind      string
	JobID     int64  // 0 for none (a file error of a group)
	JobName   string // the job, or the file for a file error
	RunID     int64  // 0 for none
	Status    string // the status of the run
	Failures  int    // the failures in a row
	Error     string // the error of the run or the file; not for Claude's context (it may hold outside text)
	ErrorKind string
	Attempt   int    // the attempt of the run, for EventStarted and EventFinished
	LogPath   string // the log of the run, for EventStarted (not recorded yet when it starts)
	At        time.Time
	// Missed tells of the jobs that missed times, for EventMissed.
	Missed *Missed
}

// Missed is what one check of the scheduler found the jobs had missed: of
// Jobs jobs that missed times of their schedules since Since, Ran ran once
// late (catch_up: once) and Skipped did not (catch_up: skip). AfterStart
// tells that it was the first check of the daemon: it did not run, rather
// than the machine slept.
type Missed struct {
	Jobs       int       `json:"jobs"`
	Ran        int       `json:"ran"`
	Skipped    int       `json:"skipped"`
	Since      time.Time `json:"since"`
	AfterStart bool      `json:"after_start,omitempty"`
}

// eventData is what an event holds besides its columns.
type eventData struct {
	Status    string  `json:"status,omitempty"`
	Failures  int     `json:"failures,omitempty"`
	Error     string  `json:"error,omitempty"`
	ErrorKind string  `json:"error_kind,omitempty"`
	Missed    *Missed `json:"missed,omitempty"`
}

var listeners struct {
	sync.Mutex
	m map[*Store]func(Event)
}

// OnEvent makes the store call f with each event it records, after it is
// recorded, such as to show it as a notification right away.
func (s *Store) OnEvent(f func(Event)) {
	listeners.Lock()
	defer listeners.Unlock()
	if listeners.m == nil {
		listeners.m = map[*Store]func(Event){}
	}
	listeners.m[s] = f
}

func (s *Store) emit(e Event) {
	listeners.Lock()
	f := listeners.m[s]
	listeners.Unlock()
	if f != nil {
		f(e)
	}
}

// AddEvent records an event, sets its ID and time, and tells the listener.
func (s *Store) AddEvent(ctx context.Context, e *Event) error {
	if e.At.IsZero() {
		e.At = time.Now()
	}
	data, err := json.Marshal(eventData{Status: e.Status, Failures: e.Failures, Error: e.Error, ErrorKind: e.ErrorKind, Missed: e.Missed})
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO events (kind, job_id, job_name, run_id, at, data) VALUES (?, ?, ?, ?, ?, ?)`,
		e.Kind, nullID(e.JobID), e.JobName, nullID(e.RunID), e.At.Unix(), string(data))
	if err != nil {
		return err
	}
	if e.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE id <= ?`, e.ID-KeepEvents); err != nil {
		return err
	}
	s.emit(*e)
	return nil
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// Events returns the events after the one of ID after (0 for any) and at or
// after the time since (zero for any), oldest first: at most limit of them,
// the newest ones when there are more.
func (s *Store) Events(ctx context.Context, after int64, since time.Time, limit int) ([]Event, error) {
	var from int64
	if !since.IsZero() {
		from = since.Unix()
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, job_id, job_name, run_id, at, data FROM
		(SELECT * FROM events WHERE id > ? AND at >= ? ORDER BY id DESC LIMIT ?) ORDER BY id`, after, from, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var (
			e        Event
			job, run sql.NullInt64
			at       int64
			data     string
			d        eventData
		)
		if err := rows.Scan(&e.ID, &e.Kind, &job, &e.JobName, &run, &at, &data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &d); err != nil {
			return nil, err
		}
		e.JobID, e.RunID, e.At = job.Int64, run.Int64, time.Unix(at, 0)
		e.Status, e.Failures, e.Error, e.ErrorKind, e.Missed = d.Status, d.Failures, d.Error, d.ErrorKind, d.Missed
		out = append(out, e)
	}
	return out, rows.Err()
}

// LastEventID is the ID of the latest event; 0 for none.
func (s *Store) LastEventID(ctx context.Context) (int64, error) {
	var id sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(id) FROM events`).Scan(&id)
	return id.Int64, err
}

// FailureState is what a job's failures are, for telling of them.
type FailureState struct {
	Failures   int        // in a row, since the latest success
	NotifiedAt *time.Time // when the failures were last told of; nil when they were not
}

// JobFailureState reads the failures of a job.
func (s *Store) JobFailureState(ctx context.Context, jobID int64) (FailureState, error) {
	var (
		f  FailureState
		at sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `SELECT failures, notified_at FROM job_state WHERE id=?`, jobID).Scan(&f.Failures, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return f, ErrNotFound
	}
	f.NotifiedAt = fromNull(at)
	return f, err
}

// SetNotified records when the failures of a job were told of; nil when they
// are over.
func (s *Store) SetNotified(ctx context.Context, jobID int64, at *time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE job_state SET notified_at=? WHERE id=?`, toNull(at), jobID)
	return err
}

// HasRunEvent reports whether an event of the kind was recorded for the run.
func (s *Store) HasRunEvent(ctx context.Context, runID int64, kind string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM events WHERE run_id=? AND kind=? LIMIT 1`, runID, kind).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
