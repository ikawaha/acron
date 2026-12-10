package store

import (
	"context"
	"database/sql"
	"fmt"
)

// schemaVersion is the PRAGMA user_version of the current schema.
//
//	0: jobs held the definitions and the state; runs referred to jobs.
//	1: the definitions moved to YAML files; jobs is their index, job_state
//	   holds the state and runs refer to it.
//	2: jobs.schedule holds the JSON of the normalized schedule, and
//	   schedule_source the string the file gave, if any. The rows of version
//	   1 hold the string in schedule; they are read as such until indexed
//	   again.
//	3: groups (the index of the group files), jobs.groups and jobs.weight,
//	   and runs.queued_at for the runs that wait for their groups.
//	4: jobs.tags.
//	5: groups.min_gap_sec, cooldown_sec, queue and starve_after_sec, and
//	   jobs.max_wait_sec.
//	6: settings, such as the time zone the next runs were computed in.
//	7: jobs.interruptible and stop_grace_sec.
//	8: jobs.history, and job_state.failures, the failures in a row since the
//	   latest success.
//	9: runs.cost_usd, num_turns, denied_tools and error_kind (from the result
//	   of claude -p), and jobs.disallowed_tools and tools.
//	10: events (what to tell the user of), job_state.notified_at and
//	   jobs.notify.
//	11: jobs.notify_command.
//	12: runs.attempt, retry_of and not_before (runs again of failed runs), and
//	   jobs.retry.
//	13: runs.input (what the process of the run got) and rerun_of.
//	14: jobs.blackout, groups.blackout and timezone.
//	15: jobs.check_spec and seen_items (the items the checks of jobs found).
//	16: runs.failed_items.
//	17: usage_hours (how often jobs started, by the hour).
//	18: sessions (the logins of the dashboard).
//	19: runs.output_truncated (part of the output was left out of the log).
//	20: jobs.spread_sec (how far the runs of a job may be put off).
//	21: api_keys (the keys of the clients of a server, with their roles).
//	22: audit (who changed or ran what).
//	23: runs.missed and runs.missed_since (the runs a late run stands for).
//	24: jobs.sandbox (the sandbox of Claude Code a prompt job runs in).
//	25: jobs.history_days and runs.output_pruned (runs kept for days, with
//	    their output and input dropped).
//	26: jobs.notify_on (the runs a job tells of besides its failures).
//	27: sessions.email (the person a login with an OIDC provider is of).
//	28: oauth_clients, oauth_consents and oauth_tokens (acron as the
//	    authorization server of its MCP).
//	29: oauth_tokens.resource (what a token is for: mcp, the MCP, or api,
//	    the REST API).
//	30: runs.denied_calls (what the denied tools were called for).
//	31: jobs.on_denied (whether a denied tool fails a run of a prompt job).
//	32: job_state.ack_run, ack_at, ack_by and ack_note (the failed run of a
//	    job a person acknowledged, so that it is not to see to).
//	33: runs.tool_calls and failed_tool_calls, and tool_errors (the calls of
//	    tools that failed in prompt runs).
const schemaVersion = 33

// stateSchema is what the files cannot tell. It is kept across index rebuilds.
const stateSchema = `
CREATE TABLE IF NOT EXISTS job_state (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	enabled     INTEGER NOT NULL DEFAULT 1,
	next_run_at INTEGER,
	created_at  INTEGER NOT NULL,
	failures    INTEGER NOT NULL DEFAULT 0,
	notified_at INTEGER,
	ack_run     INTEGER,
	ack_at      INTEGER,
	ack_by      TEXT NOT NULL DEFAULT '',
	ack_note    TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS runs (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	job_id      INTEGER NOT NULL REFERENCES job_state(id) ON DELETE CASCADE,
	trigger     TEXT NOT NULL,
	status      TEXT NOT NULL,
	started_at  INTEGER NOT NULL,
	finished_at INTEGER,
	exit_code   INTEGER,
	error       TEXT NOT NULL DEFAULT '',
	log_path    TEXT NOT NULL DEFAULT '',
	queued_at   INTEGER,
	cost_usd     REAL,
	num_turns    INTEGER NOT NULL DEFAULT 0,
	denied_tools TEXT NOT NULL DEFAULT '[]',
	denied_calls TEXT NOT NULL DEFAULT '[]',
	error_kind   TEXT NOT NULL DEFAULT '',
	attempt      INTEGER NOT NULL DEFAULT 1,
	retry_of     INTEGER,
	not_before   INTEGER,
	input        TEXT,
	rerun_of     INTEGER,
	failed_items TEXT NOT NULL DEFAULT 'null',
	output_truncated INTEGER NOT NULL DEFAULT 0,
	missed       INTEGER NOT NULL DEFAULT 0,
	missed_since INTEGER,
	output_pruned INTEGER NOT NULL DEFAULT 0,
	tool_calls        INTEGER NOT NULL DEFAULT 0,
	failed_tool_calls INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS runs_job_id ON runs(job_id, id DESC);
` + toolErrorsSchema + `
CREATE TABLE IF NOT EXISTS events (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	kind     TEXT NOT NULL,
	job_id   INTEGER,
	job_name TEXT NOT NULL DEFAULT '',
	run_id   INTEGER,
	at       INTEGER NOT NULL,
	data     TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE IF NOT EXISTS usage_hours (
	job_id   INTEGER NOT NULL REFERENCES job_state(id) ON DELETE CASCADE,
	hour     INTEGER NOT NULL,
	runs     INTEGER NOT NULL DEFAULT 0,
	cost_usd REAL NOT NULL DEFAULT 0,
	PRIMARY KEY (job_id, hour)
);
CREATE TABLE IF NOT EXISTS sessions (
	hash       TEXT PRIMARY KEY,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	email      TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS oauth_clients (
	id            TEXT PRIMARY KEY,
	name          TEXT NOT NULL,
	redirect_uris TEXT NOT NULL,
	created_at    INTEGER NOT NULL,
	last_used_at  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS oauth_consents (
	email      TEXT NOT NULL,
	client_id  TEXT NOT NULL,
	scope      TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (email, client_id)
);
CREATE TABLE IF NOT EXISTS oauth_tokens (
	hash       TEXT PRIMARY KEY,
	kind       TEXT NOT NULL,
	family     TEXT NOT NULL,
	email      TEXT NOT NULL,
	client_id  TEXT NOT NULL,
	scope      TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	used       INTEGER NOT NULL DEFAULT 0,
	resource   TEXT NOT NULL DEFAULT 'mcp'
);
CREATE INDEX IF NOT EXISTS oauth_tokens_family ON oauth_tokens(family);
CREATE TABLE IF NOT EXISTS api_keys (
	name         TEXT PRIMARY KEY,
	role         TEXT NOT NULL,
	hash         TEXT NOT NULL UNIQUE,
	created_at   INTEGER NOT NULL,
	last_used_at INTEGER
);
CREATE TABLE IF NOT EXISTS audit (
	id     INTEGER PRIMARY KEY AUTOINCREMENT,
	at     INTEGER NOT NULL,
	kind   TEXT NOT NULL,
	name   TEXT NOT NULL,
	role   TEXT NOT NULL,
	action TEXT NOT NULL,
	target TEXT NOT NULL,
	status INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS audit_target ON audit (target, id);
CREATE TABLE IF NOT EXISTS seen_items (
	job_id     INTEGER NOT NULL REFERENCES job_state(id) ON DELETE CASCADE,
	key        TEXT NOT NULL,
	status     TEXT NOT NULL,
	attempts   INTEGER NOT NULL DEFAULT 0,
	first_seen INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	run_id     INTEGER,
	PRIMARY KEY (job_id, key)
);
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// indexSchema is the index of the job files. It can be dropped and rebuilt
// from the files.
const indexSchema = `
CREATE TABLE IF NOT EXISTS jobs (
	id              INTEGER PRIMARY KEY REFERENCES job_state(id) ON DELETE CASCADE,
	name            TEXT NOT NULL UNIQUE,
	description     TEXT NOT NULL DEFAULT '',
	schedule        TEXT NOT NULL,
	schedule_source TEXT NOT NULL DEFAULT '',
	kind            TEXT NOT NULL,
	prompt          TEXT NOT NULL DEFAULT '',
	command         TEXT NOT NULL DEFAULT '',
	workdir         TEXT NOT NULL DEFAULT '',
	allowed_tools   TEXT NOT NULL DEFAULT '[]',
	permission_mode TEXT NOT NULL DEFAULT '',
	model           TEXT NOT NULL DEFAULT '',
	timeout_sec     INTEGER NOT NULL,
	catch_up        TEXT NOT NULL,
	groups          TEXT NOT NULL DEFAULT '[]',
	tags            TEXT NOT NULL DEFAULT '[]',
	weight          INTEGER NOT NULL DEFAULT 1,
	max_wait_sec    INTEGER NOT NULL DEFAULT 0,
	interruptible   INTEGER NOT NULL DEFAULT 0,
	stop_grace_sec  INTEGER NOT NULL DEFAULT 0,
	spread_sec      INTEGER NOT NULL DEFAULT 0,
	history         INTEGER NOT NULL DEFAULT 0,
	disallowed_tools TEXT NOT NULL DEFAULT '[]',
	tools           TEXT NOT NULL DEFAULT 'null',
	notify          INTEGER NOT NULL DEFAULT 1,
	notify_command  TEXT NOT NULL DEFAULT '',
	retry           TEXT NOT NULL DEFAULT 'null',
	blackout        TEXT NOT NULL DEFAULT '[]',
	check_spec      TEXT NOT NULL DEFAULT 'null',
	sandbox         TEXT NOT NULL DEFAULT 'null',
	history_days    INTEGER NOT NULL DEFAULT 0,
	notify_on       TEXT NOT NULL DEFAULT '',
	on_denied       TEXT NOT NULL DEFAULT '',
	file_path       TEXT NOT NULL,
	file_hash       TEXT NOT NULL,
	file_size       INTEGER NOT NULL,
	file_mtime      INTEGER NOT NULL,
	updated_at      INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS groups (
	name             TEXT PRIMARY KEY,
	description      TEXT NOT NULL DEFAULT '',
	max_concurrent   INTEGER NOT NULL,
	min_gap_sec      INTEGER NOT NULL DEFAULT 0,
	cooldown_sec     INTEGER NOT NULL DEFAULT 0,
	queue            TEXT NOT NULL DEFAULT 'strict',
	starve_after_sec INTEGER NOT NULL DEFAULT 1800,
	blackout         TEXT NOT NULL DEFAULT '[]',
	timezone         TEXT NOT NULL DEFAULT '',
	file_hash        TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS file_errors (
	name  TEXT PRIMARY KEY,
	error TEXT NOT NULL,
	at    INTEGER NOT NULL
);
`

// migrate brings the database to the current schema. A database of version 0
// keeps its jobs as legacy_jobs, for the catalog to write out as files (see
// LegacyJobs).
func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	switch {
	case version == schemaVersion:
		return nil
	case version > schemaVersion:
		return fmt.Errorf("the database is of a newer acron (schema %d, this one knows %d)", version, schemaVersion)
	}
	if version == 0 {
		legacy, err := s.hasTable("jobs")
		if err != nil {
			return err
		}
		if !legacy {
			_, err := s.db.Exec(stateSchema + indexSchema + fmt.Sprintf(`PRAGMA user_version = %d;`, schemaVersion))
			return err
		}
		return s.migrateFromV0()
	}
	for ; version < schemaVersion; version++ {
		if _, err := s.db.Exec(upgrades[version] + fmt.Sprintf(`PRAGMA user_version = %d;`, version+1)); err != nil {
			return fmt.Errorf("upgrade schema %d: %w", version, err)
		}
	}
	return nil
}

// upgrades[v] brings a database of version v (1 or more) to version v+1.
var upgrades = map[int]string{
	1: `ALTER TABLE jobs ADD COLUMN schedule_source TEXT NOT NULL DEFAULT '';`,
	2: `ALTER TABLE jobs ADD COLUMN groups TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE jobs ADD COLUMN weight INTEGER NOT NULL DEFAULT 1;
		ALTER TABLE runs ADD COLUMN queued_at INTEGER;
		CREATE TABLE groups (
			name           TEXT PRIMARY KEY,
			description    TEXT NOT NULL DEFAULT '',
			max_concurrent INTEGER NOT NULL,
			file_hash      TEXT NOT NULL
		);`,
	3: `ALTER TABLE jobs ADD COLUMN tags TEXT NOT NULL DEFAULT '[]';`,
	4: `ALTER TABLE jobs ADD COLUMN max_wait_sec INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE groups ADD COLUMN min_gap_sec INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE groups ADD COLUMN cooldown_sec INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE groups ADD COLUMN queue TEXT NOT NULL DEFAULT 'strict';
		ALTER TABLE groups ADD COLUMN starve_after_sec INTEGER NOT NULL DEFAULT 1800;`,
	5: `CREATE TABLE IF NOT EXISTS settings (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);`,
	6: `ALTER TABLE jobs ADD COLUMN interruptible INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE jobs ADD COLUMN stop_grace_sec INTEGER NOT NULL DEFAULT 0;`,
	7: `ALTER TABLE jobs ADD COLUMN history INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE job_state ADD COLUMN failures INTEGER NOT NULL DEFAULT 0;
		UPDATE job_state SET failures = (SELECT COUNT(*) FROM runs r WHERE r.job_id = job_state.id
			AND r.status IN ('failed', 'timeout')
			AND r.id > COALESCE((SELECT MAX(id) FROM runs o WHERE o.job_id = job_state.id AND o.status = 'success'), 0));`,
	8: `ALTER TABLE runs ADD COLUMN cost_usd REAL;
		ALTER TABLE runs ADD COLUMN num_turns INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE runs ADD COLUMN denied_tools TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE runs ADD COLUMN error_kind TEXT NOT NULL DEFAULT '';
		ALTER TABLE jobs ADD COLUMN disallowed_tools TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE jobs ADD COLUMN tools TEXT NOT NULL DEFAULT 'null';`,
	9: `CREATE TABLE IF NOT EXISTS events (
			id       INTEGER PRIMARY KEY AUTOINCREMENT,
			kind     TEXT NOT NULL,
			job_id   INTEGER,
			job_name TEXT NOT NULL DEFAULT '',
			run_id   INTEGER,
			at       INTEGER NOT NULL,
			data     TEXT NOT NULL DEFAULT '{}'
		);
		ALTER TABLE job_state ADD COLUMN notified_at INTEGER;
		ALTER TABLE jobs ADD COLUMN notify INTEGER NOT NULL DEFAULT 1;`,
	10: `ALTER TABLE jobs ADD COLUMN notify_command TEXT NOT NULL DEFAULT '';`,
	11: `ALTER TABLE runs ADD COLUMN attempt INTEGER NOT NULL DEFAULT 1;
		ALTER TABLE runs ADD COLUMN retry_of INTEGER;
		ALTER TABLE runs ADD COLUMN not_before INTEGER;
		ALTER TABLE jobs ADD COLUMN retry TEXT NOT NULL DEFAULT 'null';`,
	12: `ALTER TABLE runs ADD COLUMN input TEXT;
		ALTER TABLE runs ADD COLUMN rerun_of INTEGER;`,
	13: `ALTER TABLE jobs ADD COLUMN blackout TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE groups ADD COLUMN blackout TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE groups ADD COLUMN timezone TEXT NOT NULL DEFAULT '';`,
	14: `ALTER TABLE jobs ADD COLUMN check_spec TEXT NOT NULL DEFAULT 'null';
		CREATE TABLE IF NOT EXISTS seen_items (
			job_id     INTEGER NOT NULL REFERENCES job_state(id) ON DELETE CASCADE,
			key        TEXT NOT NULL,
			status     TEXT NOT NULL,
			attempts   INTEGER NOT NULL DEFAULT 0,
			first_seen INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			run_id     INTEGER,
			PRIMARY KEY (job_id, key)
		);`,
	15: `ALTER TABLE runs ADD COLUMN failed_items TEXT NOT NULL DEFAULT 'null';`,
	16: `CREATE TABLE IF NOT EXISTS usage_hours (
			job_id   INTEGER NOT NULL REFERENCES job_state(id) ON DELETE CASCADE,
			hour     INTEGER NOT NULL,
			runs     INTEGER NOT NULL DEFAULT 0,
			cost_usd REAL NOT NULL DEFAULT 0,
			PRIMARY KEY (job_id, hour)
		);`,
	17: `CREATE TABLE IF NOT EXISTS sessions (
			hash       TEXT PRIMARY KEY,
			created_at INTEGER NOT NULL,
			expires_at INTEGER NOT NULL
		);`,
	18: `ALTER TABLE runs ADD COLUMN output_truncated INTEGER NOT NULL DEFAULT 0;`,
	19: `ALTER TABLE jobs ADD COLUMN spread_sec INTEGER NOT NULL DEFAULT 0;`,
	20: `CREATE TABLE IF NOT EXISTS api_keys (
			name         TEXT PRIMARY KEY,
			role         TEXT NOT NULL,
			hash         TEXT NOT NULL UNIQUE,
			created_at   INTEGER NOT NULL,
			last_used_at INTEGER
		);`,
	21: `CREATE TABLE IF NOT EXISTS audit (
			id     INTEGER PRIMARY KEY AUTOINCREMENT,
			at     INTEGER NOT NULL,
			kind   TEXT NOT NULL,
			name   TEXT NOT NULL,
			role   TEXT NOT NULL,
			action TEXT NOT NULL,
			target TEXT NOT NULL,
			status INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS audit_target ON audit (target, id);`,
	22: `ALTER TABLE runs ADD COLUMN missed INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE runs ADD COLUMN missed_since INTEGER;`,
	23: `ALTER TABLE jobs ADD COLUMN sandbox TEXT NOT NULL DEFAULT 'null';`,
	24: `ALTER TABLE jobs ADD COLUMN history_days INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE runs ADD COLUMN output_pruned INTEGER NOT NULL DEFAULT 0;`,
	25: `ALTER TABLE jobs ADD COLUMN notify_on TEXT NOT NULL DEFAULT '';`,
	26: `ALTER TABLE sessions ADD COLUMN email TEXT NOT NULL DEFAULT '';`,
	27: `CREATE TABLE IF NOT EXISTS oauth_clients (
	id            TEXT PRIMARY KEY,
	name          TEXT NOT NULL,
	redirect_uris TEXT NOT NULL,
	created_at    INTEGER NOT NULL,
	last_used_at  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS oauth_consents (
	email      TEXT NOT NULL,
	client_id  TEXT NOT NULL,
	scope      TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (email, client_id)
);
CREATE TABLE IF NOT EXISTS oauth_tokens (
	hash       TEXT PRIMARY KEY,
	kind       TEXT NOT NULL,
	family     TEXT NOT NULL,
	email      TEXT NOT NULL,
	client_id  TEXT NOT NULL,
	scope      TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	used       INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS oauth_tokens_family ON oauth_tokens(family);
`,
	28: `ALTER TABLE oauth_tokens ADD COLUMN resource TEXT NOT NULL DEFAULT 'mcp';`,
	29: `ALTER TABLE runs ADD COLUMN denied_calls TEXT NOT NULL DEFAULT '[]';`,
	30: `ALTER TABLE jobs ADD COLUMN on_denied TEXT NOT NULL DEFAULT '';`,
	31: `ALTER TABLE job_state ADD COLUMN ack_run INTEGER;
		ALTER TABLE job_state ADD COLUMN ack_at INTEGER;
		ALTER TABLE job_state ADD COLUMN ack_by TEXT NOT NULL DEFAULT '';
		ALTER TABLE job_state ADD COLUMN ack_note TEXT NOT NULL DEFAULT '';`,
	32: `ALTER TABLE runs ADD COLUMN tool_calls INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE runs ADD COLUMN failed_tool_calls INTEGER NOT NULL DEFAULT 0;` + toolErrorsSchema,
}

// toolErrorsSchema holds the calls of tools that failed in prompt runs,
// which go with their runs. at is in milliseconds.
const toolErrorsSchema = `
CREATE TABLE IF NOT EXISTS tool_errors (
	id      INTEGER PRIMARY KEY,
	run_id  INTEGER NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
	at      INTEGER NOT NULL,
	item    TEXT NOT NULL DEFAULT '',
	tool    TEXT NOT NULL,
	call    TEXT NOT NULL,
	message TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS tool_errors_run ON tool_errors(run_id);
CREATE INDEX IF NOT EXISTS tool_errors_at ON tool_errors(at);
`

func (s *Store) hasTable(name string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return n > 0, err
}

// migrateFromV0 moves the state of the jobs to job_state, points runs at it,
// and keeps the old jobs table as legacy_jobs. IDs stay the same, so runs,
// log directories and the files written from legacy_jobs agree.
func (s *Store) migrateFromV0() error {
	// The foreign keys cannot be switched inside a transaction. With one
	// connection, this applies to the transaction below.
	if _, err := s.db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer s.db.Exec(`PRAGMA foreign_keys = ON`)

	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	steps := []string{
		`ALTER TABLE jobs RENAME TO legacy_jobs`,
		`ALTER TABLE runs RENAME TO legacy_runs`,
		`DROP INDEX IF EXISTS runs_job_id`,
		stateSchema,
		`INSERT INTO job_state (id, enabled, next_run_at, created_at)
			SELECT id, enabled, next_run_at, created_at FROM legacy_jobs`,
		`INSERT INTO runs (id, job_id, trigger, status, started_at, finished_at, exit_code, error, log_path)
			SELECT id, job_id, trigger, status, started_at, finished_at, exit_code, error, log_path FROM legacy_runs`,
		indexSchema,
		fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion),
	}
	for _, q := range steps {
		if _, err := tx.Exec(q); err != nil {
			return fmt.Errorf("%s: %w", firstLine(q), err)
		}
	}
	// Do not give out again the IDs of jobs and runs deleted before: their log
	// directories and files may still be there.
	for from, to := range map[string]string{"legacy_jobs": "job_state", "legacy_runs": "runs"} {
		if err := keepSequence(tx, from, to); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// keepSequence makes the AUTOINCREMENT of table to continue after the last
// ID that table from gave out.
func keepSequence(tx *sql.Tx, from, to string) error {
	var seq sql.NullInt64
	if err := tx.QueryRow(`SELECT MAX(seq) FROM sqlite_sequence WHERE name=?`, from).Scan(&seq); err != nil {
		return err
	}
	if !seq.Valid {
		return nil
	}
	if _, err := tx.Exec(`INSERT INTO sqlite_sequence (name, seq) SELECT ?, 0
		WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name=?)`, to, to); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE sqlite_sequence SET seq=MAX(seq, ?) WHERE name=?`, seq.Int64, to)
	return err
}

func firstLine(q string) string {
	for i, c := range q {
		if c == '\n' {
			return q[:i]
		}
	}
	return q
}

// LegacyJobs returns the jobs of a database migrated from version 0, which
// are still to be written out as files. It returns none once DropLegacyJobs
// was called.
func (s *Store) LegacyJobs(ctx context.Context) ([]*Job, error) {
	ok, err := s.hasTable("legacy_jobs")
	if err != nil || !ok {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT l.id, l.name, l.description, l.schedule, '', l.kind, l.prompt, l.command,
		l.workdir, l.allowed_tools, l.permission_mode, l.model, l.timeout_sec, l.catch_up, '[]', '[]', 1, 0, 0, 0, 0, 0, '[]', 'null', 1, '', 'null', '[]', 'null', 'null', 0, '', '', '',
		st.enabled, st.next_run_at, st.created_at, l.updated_at, st.ack_run, st.ack_at, st.ack_by, st.ack_note
		FROM legacy_jobs l JOIN job_state st ON st.id = l.id ORDER BY l.name`)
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

// DropLegacyJobs drops the jobs of version 0, once they are written out as files.
func (s *Store) DropLegacyJobs(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DROP TABLE IF EXISTS legacy_jobs`)
	return err
}
