package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
)

// schemaV0 is the schema before the job files: jobs held the definitions
// and the state, and runs referred to jobs.
const schemaV0 = `
CREATE TABLE jobs (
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
CREATE TABLE runs (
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
CREATE INDEX runs_job_id ON runs(job_id, id DESC);
`

func TestMigrateFromV0(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "acron.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		schemaV0,
		// Job 2 and runs 3 and 4 were deleted: their IDs are not to be given out again.
		`INSERT INTO jobs (id, name, schedule, kind, command, workdir, allowed_tools, timeout_sec, catch_up, enabled, next_run_at, created_at, updated_at)
			VALUES (1, 'daily', '0 9 * * *', 'command', 'true', '/tmp', '["Read"]', 1800, 'once', 1, 1000, 10, 20),
			       (3, 'paused', '@once 2026-11-27T10:00', 'prompt', '', '/tmp', '[]', 600, 'skip', 0, NULL, 30, 40)`,
		`UPDATE jobs SET prompt='hi' WHERE id=3`,
		`UPDATE sqlite_sequence SET seq=4 WHERE name='jobs'`,
		`INSERT INTO runs (id, job_id, trigger, status, started_at) VALUES (1, 1, 'schedule', 'success', 100), (2, 3, 'manual', 'failed', 200)`,
		`INSERT INTO runs (id, job_id, trigger, status, started_at) VALUES (4, 1, 'schedule', 'success', 300)`,
		`DELETE FROM runs WHERE id=4`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	legacy, err := st.LegacyJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacy) != 2 {
		t.Fatalf("legacy jobs = %d, want 2", len(legacy))
	}
	daily, paused := legacy[0], legacy[1]
	if daily.ID != 1 || daily.Name != "daily" || daily.Schedule.Type != schedule.Daily || daily.ScheduleSource != "0 9 * * *" || !daily.Enabled || daily.NextRunAt == nil || daily.NextRunAt.Unix() != 1000 ||
		len(daily.AllowedTools) != 1 || daily.TimeoutSec != 1800 {
		t.Errorf("daily = %+v", daily)
	}
	if paused.ID != 3 || paused.Enabled || paused.NextRunAt != nil || paused.Prompt != "hi" || paused.CatchUp != CatchUpSkip {
		t.Errorf("paused = %+v", paused)
	}

	// The runs are kept, and refer to the state of their jobs.
	if runs, err := st.ListRuns(ctx, 1, 10); err != nil || len(runs) != 1 {
		t.Errorf("runs of job 1 = %v, %v", runs, err)
	}
	if state, err := st.GetJobState(ctx, 3); err != nil || !state.Exists || state.Enabled {
		t.Errorf("state of job 3 = %+v, %v", state, err)
	}

	// IDs continue after the ones given out before.
	id, err := st.NewJobID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if id != 5 {
		t.Errorf("new job ID = %d, want 5", id)
	}
	r := &Run{JobID: 1, Trigger: TriggerManual, Status: StatusSuccess}
	if err := st.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	if r.ID != 5 {
		t.Errorf("new run ID = %d, want 5", r.ID)
	}

	// Deleting a job deletes its runs.
	if err := st.DeleteJob(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetRun(ctx, 2); err != ErrNotFound {
		t.Errorf("run of a deleted job: err = %v, want not found", err)
	}

	if err := st.DropLegacyJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if legacy, err := st.LegacyJobs(ctx); err != nil || legacy != nil {
		t.Errorf("legacy jobs after drop = %v, %v", legacy, err)
	}

	// Opened again, it is not migrated again.
	st.Close()
	st2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st2.Close()
}

func TestMigrateFromV1(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "acron.db")
	st := openPath(t, path)
	j := newJob(t, st, time.Now())
	// Make it an index of version 1: the schedule as a string, no source.
	for _, q := range []string{
		`DROP TABLE tool_errors`,
		`ALTER TABLE runs DROP COLUMN tool_calls`,
		`ALTER TABLE runs DROP COLUMN failed_tool_calls`,
		`ALTER TABLE jobs DROP COLUMN on_denied`,
		`ALTER TABLE job_state DROP COLUMN ack_run`,
		`ALTER TABLE job_state DROP COLUMN ack_at`,
		`ALTER TABLE job_state DROP COLUMN ack_by`,
		`ALTER TABLE job_state DROP COLUMN ack_note`,
		`ALTER TABLE jobs DROP COLUMN notify_on`,
		`ALTER TABLE jobs DROP COLUMN history_days`,
		`ALTER TABLE runs DROP COLUMN output_pruned`,
		`ALTER TABLE jobs DROP COLUMN sandbox`,
		`ALTER TABLE runs DROP COLUMN missed`,
		`ALTER TABLE runs DROP COLUMN missed_since`,
		`ALTER TABLE jobs DROP COLUMN schedule_source`,
		`ALTER TABLE jobs DROP COLUMN groups`,
		`ALTER TABLE jobs DROP COLUMN tags`,
		`ALTER TABLE jobs DROP COLUMN weight`,
		`ALTER TABLE jobs DROP COLUMN max_wait_sec`,
		`ALTER TABLE jobs DROP COLUMN interruptible`,
		`ALTER TABLE jobs DROP COLUMN stop_grace_sec`,
		`ALTER TABLE jobs DROP COLUMN history`,
		`ALTER TABLE job_state DROP COLUMN failures`,
		`ALTER TABLE jobs DROP COLUMN disallowed_tools`,
		`ALTER TABLE jobs DROP COLUMN tools`,
		`ALTER TABLE runs DROP COLUMN cost_usd`,
		`ALTER TABLE runs DROP COLUMN num_turns`,
		`ALTER TABLE runs DROP COLUMN denied_tools`,
		`ALTER TABLE runs DROP COLUMN denied_calls`,
		`ALTER TABLE runs DROP COLUMN error_kind`,
		`ALTER TABLE job_state DROP COLUMN notified_at`,
		`ALTER TABLE jobs DROP COLUMN notify`,
		`ALTER TABLE jobs DROP COLUMN notify_command`,
		`ALTER TABLE jobs DROP COLUMN retry`,
		`ALTER TABLE runs DROP COLUMN attempt`,
		`ALTER TABLE runs DROP COLUMN retry_of`,
		`ALTER TABLE runs DROP COLUMN not_before`,
		`ALTER TABLE runs DROP COLUMN input`,
		`ALTER TABLE runs DROP COLUMN rerun_of`,
		`ALTER TABLE jobs DROP COLUMN blackout`,
		`ALTER TABLE jobs DROP COLUMN check_spec`,
		`DROP TABLE seen_items`,
		`ALTER TABLE runs DROP COLUMN failed_items`,
		`ALTER TABLE runs DROP COLUMN output_truncated`,
		`ALTER TABLE jobs DROP COLUMN spread_sec`,
		`DROP TABLE usage_hours`,
		`DROP TABLE sessions`,
		`DROP TABLE oauth_clients`,
		`DROP TABLE oauth_consents`,
		`DROP TABLE oauth_tokens`,
		`DROP TABLE events`,
		`ALTER TABLE runs DROP COLUMN queued_at`,
		`DROP TABLE groups`,
		`UPDATE jobs SET schedule='0 9 * * 1-5'`,
		`PRAGMA user_version = 1`,
	} {
		if _, err := st.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	st = openPath(t, path)
	got, err := st.GetJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Groups != nil && len(got.Groups) != 0 || got.Weight != 1 {
		t.Errorf("groups %v, weight %d after the upgrade", got.Groups, got.Weight)
	}
	if got.Schedule.Type != schedule.Weekdays || got.ScheduleSource != "0 9 * * 1-5" {
		t.Errorf("schedule = %+v, source %q", got.Schedule, got.ScheduleSource)
	}
	// Indexed again, it is saved in the form of version 2.
	if err := st.IndexJob(ctx, got, File{Path: "job.yaml"}); err != nil {
		t.Fatal(err)
	}
	var raw, source string
	if err := st.db.QueryRow(`SELECT schedule, schedule_source FROM jobs WHERE id=?`, j.ID).Scan(&raw, &source); err != nil {
		t.Fatal(err)
	}
	if raw != `{"type":"weekdays","at":["09:00"]}` || source != "0 9 * * 1-5" {
		t.Errorf("saved %s, source %q", raw, source)
	}
}

func openPath(t *testing.T, path string) *Store {
	t.Helper()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}
