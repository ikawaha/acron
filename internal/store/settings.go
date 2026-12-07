package store

import (
	"context"
	"database/sql"
	"errors"
)

// SettingTimezone is the time zone the next runs of the jobs were computed
// in, to tell when acron's changes.
const SettingTimezone = "timezone"

// SettingTraceSalt is the random value, in hex, that the IDs of the traces
// of runs follow from (see telemetry.WithTraceSalt): kept, so that a run
// taken back by a daemon started again keeps its trace.
const SettingTraceSalt = "trace_salt"

// Setting reads a setting; empty when it is not set.
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetSetting writes a setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}
