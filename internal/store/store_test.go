package store

import (
	"context"
	"path/filepath"
	"strings"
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
	requeued, aborted, err := st.AbortRunning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 1 || len(aborted) != 1 || aborted[0].ID != ids[StatusRunning] || aborted[0].Status != StatusAborted {
		t.Errorf("requeued %d, aborted %+v; want the pending run back in the queue, the running one aborted", requeued, aborted)
	}
	for status, want := range map[string]struct{ status, error string }{
		StatusPending: {StatusQueued, ""}, // it did nothing: it runs now
		StatusRunning: {StatusAborted, ErrorAbortedWhileRunning},
		StatusSuccess: {StatusSuccess, ""},
	} {
		got, _ := st.GetRun(ctx, ids[status])
		if got.Status != want.status || got.Error != want.error {
			t.Errorf("%s run: got %s %q, want %s %q", status, got.Status, got.Error, want.status, want.error)
		}
	}
	if got, _ := st.GetRun(ctx, ids[StatusPending]); got.QueuedAt == nil {
		t.Errorf("the requeued run has no queued_at")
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

func TestRunAttempts(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	first := &Run{JobID: j.ID, Trigger: TriggerSchedule, Status: StatusFailed, StartedAt: time.Now()}
	if err := st.CreateRun(ctx, first); err != nil {
		t.Fatal(err)
	}
	nb := time.Unix(time.Now().Add(time.Minute).Unix(), 0)
	again := &Run{JobID: j.ID, Trigger: TriggerRetry, Status: StatusQueued, StartedAt: time.Now(), QueuedAt: &nb,
		Attempt: 2, RetryOf: first.ID, NotBefore: &nb}
	if err := st.CreateRun(ctx, again); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id      int64
		attempt int
		of      int64
		nb      *time.Time
	}{{first.ID, 1, 0, nil}, {again.ID, 2, first.ID, &nb}} {
		r, err := st.GetRun(ctx, c.id)
		if err != nil || r.Attempt != c.attempt || r.RetryOf != c.of || (r.NotBefore == nil) != (c.nb == nil) ||
			(c.nb != nil && !r.NotBefore.Equal(*c.nb)) {
			t.Errorf("run %d: %+v, %v", c.id, r, err)
		}
	}
}

func TestRetryRunsAgain(t *testing.T) {
	r := &Retry{MaxAttempts: 3, Backoff: time.Minute, On: []string{StatusFailed, StatusAborted}}
	for _, c := range []struct {
		run  Run
		want bool
	}{
		{Run{Status: StatusFailed, Attempt: 1}, true},
		{Run{Status: StatusFailed, Attempt: 2}, true},
		{Run{Status: StatusFailed, Attempt: 3}, false}, // the last
		{Run{Status: StatusAborted, Attempt: 1}, true},
		{Run{Status: StatusTimeout, Attempt: 1}, false}, // not in on
		{Run{Status: StatusDenied, Attempt: 1}, false},
		{Run{Status: StatusSuccess, Attempt: 1}, false},
		{Run{Status: StatusFailed, Attempt: 1, ErrorKind: ErrorTransient}, true},
		{Run{Status: StatusFailed, Attempt: 1, ErrorKind: ErrorPermanent}, false},
		{Run{Status: StatusFailed, Attempt: 1, ErrorKind: ErrorConfig}, false},
	} {
		if got := r.RunsAgain(&c.run); got != c.want {
			t.Errorf("%+v: %v, want %v", c.run, got, c.want)
		}
	}
	if (*Retry)(nil).RunsAgain(&Run{Status: StatusFailed, Attempt: 1}) {
		t.Error("no retry runs again")
	}
	for n, want := range map[int]time.Duration{1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 6: 30 * time.Minute, 20: 30 * time.Minute} {
		if got := r.Wait(n); got != want {
			t.Errorf("wait after attempt %d = %s, want %s", n, got, want)
		}
	}
}

// The tools and the calls denied of a run come back as they were kept, and
// a run with none gives none.
func TestFinishRunDenied(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	for _, c := range []struct {
		tools, calls []string
	}{
		{[]string{"Bash"}, []string{"Bash(git fetch origin)", "Bash(git push)"}},
		{nil, nil},
	} {
		r := &Run{JobID: j.ID, Trigger: TriggerManual, Status: StatusRunning, StartedAt: time.Unix(time.Now().Unix(), 0)}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		fin := time.Now()
		r.Status, r.FinishedAt, r.DeniedTools, r.DeniedCalls = StatusDenied, &fin, c.tools, c.calls
		if err := st.FinishRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		got, err := st.GetRun(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(got.DeniedTools, ",") != strings.Join(c.tools, ",") || strings.Join(got.DeniedCalls, ",") != strings.Join(c.calls, ",") {
			t.Errorf("got %q, %q; want %q, %q", got.DeniedTools, got.DeniedCalls, c.tools, c.calls)
		}
	}
}
