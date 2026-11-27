package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func newJob(t *testing.T, st *Store, next time.Time) *Job {
	t.Helper()
	j := &Job{Name: "job", Schedule: schedule.MustParse("*/5 * * * *"), Kind: KindCommand, Command: "true", Workdir: t.TempDir(),
		TimeoutSec: 60, CatchUp: CatchUpOnce, Enabled: true, NextRunAt: &next}
	ctx := context.Background()
	id, err := st.NewJobID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	j.ID = id
	if err := st.IndexJob(ctx, j, File{Path: "job.yaml"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobState(ctx, id, j.Enabled, j.NextRunAt); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestCreateRunAndAdvance(t *testing.T) {
	ctx := context.Background()
	due := time.Unix(time.Now().Unix(), 0)
	next := due.Add(5 * time.Minute)

	t.Run("both are saved", func(t *testing.T) {
		st := openTest(t)
		j := newJob(t, st, due)
		r := &Run{JobID: j.ID, Trigger: TriggerSchedule, Status: StatusPending, StartedAt: due}
		if err := st.CreateRunAndAdvance(ctx, r, &next); err != nil {
			t.Fatal(err)
		}
		got, _ := st.GetJob(ctx, j.ID)
		if !got.NextRunAt.Equal(next) {
			t.Errorf("next run = %v, want %v", got.NextRunAt, next)
		}
		if _, err := st.GetRun(ctx, r.ID); err != nil {
			t.Errorf("run not saved: %v", err)
		}
	})

	t.Run("neither is saved when recording the run fails", func(t *testing.T) {
		st := openTest(t)
		j := newJob(t, st, due)
		if _, err := st.db.Exec(`CREATE TRIGGER fail BEFORE INSERT ON runs BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
			t.Fatal(err)
		}
		r := &Run{JobID: j.ID, Trigger: TriggerSchedule, Status: StatusPending, StartedAt: due}
		if err := st.CreateRunAndAdvance(ctx, r, &next); err == nil {
			t.Fatal("want an error")
		}
		got, _ := st.GetJob(ctx, j.ID)
		if !got.NextRunAt.Equal(due) {
			t.Errorf("next run = %v, want it to stay due at %v", got.NextRunAt, due)
		}
	})
}

func TestAbortRunning(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	ids := map[string]int64{}
	for _, status := range []string{StatusPending, StatusRunning, StatusSuccess} {
		r := &Run{JobID: j.ID, Trigger: TriggerSchedule, Status: status, StartedAt: time.Now()}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		ids[status] = r.ID
	}
	n, err := st.AbortRunning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("aborted %d runs, want 2", n)
	}
	for status, want := range map[string]struct{ status, error string }{
		StatusPending: {StatusAborted, ErrorAbortedBeforeStart},
		StatusRunning: {StatusAborted, ErrorAbortedWhileRunning},
		StatusSuccess: {StatusSuccess, ""},
	} {
		got, _ := st.GetRun(ctx, ids[status])
		if got.Status != want.status || got.Error != want.error {
			t.Errorf("%s run: got %s %q, want %s %q", status, got.Status, got.Error, want.status, want.error)
		}
	}
}

func TestGroupActivities(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	j.Groups = []string{"api"}
	if err := st.IndexJob(ctx, j, File{Path: "job.yaml"}); err != nil {
		t.Fatal(err)
	}
	at := func(sec int64) *time.Time { v := time.Unix(sec, 0); return &v }
	for _, r := range []*Run{
		{Status: StatusSuccess, StartedAt: *at(100), FinishedAt: at(150)},
		{Status: StatusFailed, StartedAt: *at(200), FinishedAt: at(260)},
		// None of these started a process: they do not count.
		{Status: StatusSkipped, StartedAt: *at(900), FinishedAt: at(900)},
		{Status: StatusAborted, StartedAt: *at(910), FinishedAt: at(910), Error: ErrorCanceledBeforeStart},
		{Status: StatusStopped, StartedAt: *at(915), FinishedAt: at(915), Error: ErrorCanceledBeforeStart},
		{Status: StatusAborted, StartedAt: *at(920), FinishedAt: at(920), Error: ErrorAbortedBeforeStart},
		{Status: StatusQueued, StartedAt: *at(930), QueuedAt: at(930)},
	} {
		r.JobID, r.Trigger = j.ID, TriggerSchedule
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.GroupActivities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a := got["api"]; a.LastStart.Unix() != 200 || a.LastEnd.Unix() != 260 || len(got) != 1 {
		t.Errorf("activities = %+v", got)
	}
}

func TestSettings(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	if v, err := st.Setting(ctx, SettingTimezone); err != nil || v != "" {
		t.Fatalf("unset: %q, %v", v, err)
	}
	for _, v := range []string{"Asia/Tokyo", "UTC"} {
		if err := st.SetSetting(ctx, SettingTimezone, v); err != nil {
			t.Fatal(err)
		}
		if got, err := st.Setting(ctx, SettingTimezone); err != nil || got != v {
			t.Errorf("got %q, %v, want %q", got, err, v)
		}
	}
}

func TestLastResults(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	if r, err := st.LastResult(ctx, j.ID); r != nil || err != nil {
		t.Fatalf("no runs: %v, %v", r, err)
	}
	for i, status := range []string{StatusFailed, StatusStopped, StatusStopped} {
		r := &Run{JobID: j.ID, Trigger: TriggerManual, Status: status, StartedAt: time.Unix(int64(100+i), 0)}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	last, _ := st.LastRuns(ctx)
	results, _ := st.LastResults(ctx)
	one, err := st.LastResult(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if last[j.ID].Status != StatusStopped || results[j.ID].Status != StatusFailed || one.Status != StatusFailed {
		t.Errorf("last = %s, result = %s, one = %s", last[j.ID].Status, results[j.ID].Status, one.Status)
	}
}
