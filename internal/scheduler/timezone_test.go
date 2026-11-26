package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// setLocal sets the time zone of acron for a test.
func setLocal(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	prev := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = prev })
	return loc
}

func TestApplyTimezone(t *testing.T) {
	ctx := context.Background()
	_, st := newTestScheduler(t)
	tokyo := setLocal(t, "Asia/Tokyo")
	ny, _ := time.LoadLocation("America/New_York")
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, tokyo) // 03:00 UTC

	at := func(day, hour int, loc *time.Location) *time.Time {
		v := time.Date(2026, 11, day, hour, 0, 0, 0, loc)
		return &v
	}
	add := func(name, spec string, enabled bool, next *time.Time) *store.Job {
		j := &store.Job{Name: name, Schedule: schedule.MustParse(spec), Kind: store.KindCommand, Command: "true",
			Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: enabled, NextRunAt: next}
		addJob(t, st, j)
		return j
	}
	daily := add("daily", "daily 09:00", true, at(28, 9, tokyo))
	missed := add("missed", "daily 09:00", true, at(27, 9, tokyo)) // passed while the daemon was stopped
	own := add("own", "daily 09:00", true, at(28, 9, ny))
	own.Schedule.Timezone = "America/New_York"
	if err := st.IndexJob(ctx, own, store.File{Path: "own.yaml"}); err != nil {
		t.Fatal(err)
	}
	paused := add("paused", "daily 09:00", false, nil)

	// The first time, it is recorded: nothing changes.
	if n, err := ApplyTimezone(ctx, st, "Asia/Tokyo", now); err != nil || n != 0 {
		t.Fatalf("first: n = %d, err = %v", n, err)
	}
	// The same again: nothing changes.
	if n, err := ApplyTimezone(ctx, st, "Asia/Tokyo", now); err != nil || n != 0 {
		t.Fatalf("same: n = %d, err = %v", n, err)
	}

	// acron moves to UTC.
	setLocal(t, "UTC")
	n, err := ApplyTimezone(ctx, st, "UTC", now)
	if err != nil {
		t.Fatal(err)
	}
	next := func(j *store.Job) *time.Time {
		t.Helper()
		got, err := st.GetJob(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.NextRunAt
	}
	for _, c := range []struct {
		job  *store.Job
		want *time.Time
	}{
		{daily, at(27, 9, time.UTC)},  // the first 09:00 UTC after now (03:00 UTC)
		{missed, at(27, 9, time.UTC)}, // the first after the missed one (00:00 UTC): still to catch up
		{own, at(28, 9, ny)},          // its own time zone: kept
		{paused, nil},
	} {
		got := next(c.job)
		if (got == nil) != (c.want == nil) || got != nil && !got.Equal(*c.want) {
			t.Errorf("%s: next = %v, want %v", c.job.Name, got, c.want)
		}
	}
	if n != 2 {
		t.Errorf("n = %d, want 2", n)
	}
	if v, _ := st.Setting(ctx, store.SettingTimezone); v != "UTC" {
		t.Errorf("recorded %q, want UTC", v)
	}
}
