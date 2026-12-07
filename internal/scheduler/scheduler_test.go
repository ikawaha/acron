package scheduler

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

func newTestScheduler(t *testing.T) (*Scheduler, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(st, &Runner{LogDir: filepath.Join(dir, "logs"), Log: log}, log), st
}

func createJob(t *testing.T, st *store.Store, name, command, catchUp string, next time.Time) *store.Job {
	t.Helper()
	return createJobWithSchedule(t, st, name, "*/5 * * * *", command, catchUp, next)
}

func createJobWithSchedule(t *testing.T, st *store.Store, name, expr, command, catchUp string, next time.Time) *store.Job {
	t.Helper()
	j := &store.Job{
		Name: name, Schedule: schedule.MustParse(expr), Kind: store.KindCommand, Command: command, Workdir: t.TempDir(),
		TimeoutSec: 60, CatchUp: catchUp, Enabled: true, NextRunAt: &next,
	}
	addJob(t, st, j)
	return j
}

// addJob records a job in the index and its state, as the catalog does for a file.
func addJob(t *testing.T, st *store.Store, j *store.Job) {
	t.Helper()
	ctx := context.Background()
	id, err := st.NewJobID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	j.ID = id
	if err := st.IndexJob(ctx, j, store.File{Path: j.Name + ".yaml"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobState(ctx, id, j.Enabled, j.NextRunAt); err != nil {
		t.Fatal(err)
	}
}

func waitIdle(t *testing.T, s *Scheduler, jobID int64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for s.IsRunning(jobID) {
		if time.Now().After(deadline) {
			t.Fatal("job did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.wg.Wait()
}

func runs(t *testing.T, st *store.Store, jobID int64) []*store.Run {
	t.Helper()
	rs, err := st.ListRuns(context.Background(), jobID, 100)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

func skipOnWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
}

func TestCheckDue(t *testing.T) {
	skipOnWindows(t)
	now := time.Date(2026, 11, 26, 9, 0, 30, 0, time.Local)
	tests := []struct {
		name        string
		due         time.Time
		catchUp     string
		wantRuns    int
		wantTrigger string
		wantStatus  string
	}{
		{"on time", now.Add(-30 * time.Second), store.CatchUpOnce, 1, store.TriggerSchedule, store.StatusSuccess},
		{"not due yet", now.Add(time.Minute), store.CatchUpOnce, 0, "", ""},
		{"missed, catch up once", now.Add(-3 * time.Hour), store.CatchUpOnce, 1, store.TriggerCatchUp, store.StatusSuccess},
		{"missed, skip", now.Add(-3 * time.Hour), store.CatchUpSkip, 1, store.TriggerCatchUp, store.StatusSkipped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, st := newTestScheduler(t)
			s.now = func() time.Time { return now }
			j := createJob(t, st, "job", "true", tt.catchUp, tt.due)

			s.step(context.Background())
			waitIdle(t, s, j.ID)

			rs := runs(t, st, j.ID)
			if len(rs) != tt.wantRuns {
				t.Fatalf("runs = %d, want %d", len(rs), tt.wantRuns)
			}
			got, _ := st.GetJob(context.Background(), j.ID)
			if tt.wantRuns == 0 {
				if !got.NextRunAt.Equal(tt.due.Truncate(time.Second)) {
					t.Errorf("next run changed to %v", got.NextRunAt)
				}
				return
			}
			if rs[0].Trigger != tt.wantTrigger || rs[0].Status != tt.wantStatus {
				t.Errorf("run = %s/%s, want %s/%s", rs[0].Trigger, rs[0].Status, tt.wantTrigger, tt.wantStatus)
			}
			// The next run is the next scheduled time after now, so missed runs are not run one by one.
			want := time.Date(2026, 11, 26, 9, 5, 0, 0, time.Local)
			if got.NextRunAt == nil || !got.NextRunAt.Equal(want) {
				t.Errorf("next run = %v, want %v", got.NextRunAt, want)
			}
		})
	}
}

func TestOverlapIsSkipped(t *testing.T) {
	skipOnWindows(t)
	s, st := newTestScheduler(t)
	now := time.Now().Round(0)
	s.now = func() time.Time { return now }
	j := createJob(t, st, "slow", "sleep 1", store.CatchUpOnce, now.Add(-time.Second))

	s.step(context.Background()) // starts the run
	if !s.IsRunning(j.ID) {
		t.Fatal("job is not running")
	}
	// Due again while the first run goes on.
	again := now.Add(-time.Second)
	if err := st.SetNextRun(context.Background(), j.ID, &again); err != nil {
		t.Fatal(err)
	}
	s.step(context.Background())
	if _, err := s.RunNow(context.Background(), j, false); err != ErrAlreadyRunning {
		t.Errorf("RunNow while running: err = %v, want ErrAlreadyRunning", err)
	}
	waitIdle(t, s, j.ID)

	rs := runs(t, st, j.ID)
	if len(rs) != 2 {
		t.Fatalf("runs = %d, want 2", len(rs))
	}
	if rs[0].Status != store.StatusSkipped || rs[1].Status != store.StatusSuccess {
		t.Errorf("statuses = %s, %s; want skipped, success", rs[0].Status, rs[1].Status)
	}
}

func TestRunnerResults(t *testing.T) {
	skipOnWindows(t)
	tests := []struct {
		name       string
		command    string
		timeout    int
		wantStatus string
		wantCode   int
	}{
		{"success", "echo ok", 60, store.StatusSuccess, 0},
		{"failure", "exit 3", 60, store.StatusFailed, 3},
		// The child of the shell must be killed too, or Run would wait for it.
		{"timeout", "sleep 30 & wait", 1, store.StatusTimeout, -1},
	}
	for mode, supervisor := range supervisors() {
		for _, tt := range tests {
			t.Run(mode+"/"+tt.name, func(t *testing.T) {
				s, st := newTestScheduler(t)
				setSupervisor(s, supervisor)
				j := createJob(t, st, "job", tt.command, store.CatchUpOnce, time.Now())
				j.TimeoutSec = tt.timeout
				run := &store.Run{JobID: j.ID, Trigger: store.TriggerManual, Status: store.StatusRunning, StartedAt: time.Now()}
				if err := st.CreateRun(context.Background(), run); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				s.runner.Run(context.Background(), j, run, nil)
				if d := time.Since(start); d > 15*time.Second {
					t.Errorf("took %v", d)
				}
				if run.Status != tt.wantStatus {
					t.Errorf("status = %s (%s), want %s", run.Status, run.Error, tt.wantStatus)
				}
				if run.ExitCode == nil || *run.ExitCode != tt.wantCode {
					t.Errorf("exit code = %v, want %d", run.ExitCode, tt.wantCode)
				}
				if run.FinishedAt == nil || run.LogPath == "" {
					t.Errorf("finished_at or log path missing: %+v", run)
				}
			})
		}
	}
}

func TestAbortRunningOnStart(t *testing.T) {
	s, st := newTestScheduler(t)
	j := createJob(t, st, "job", "true", store.CatchUpOnce, time.Now().Add(time.Hour))
	stale := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusRunning, StartedAt: time.Now()}
	if err := st.CreateRun(context.Background(), stale); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := s.Run(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetRun(context.Background(), stale.ID)
	if got.Status != store.StatusAborted {
		t.Errorf("status = %s, want aborted", got.Status)
	}
}

func TestOnce(t *testing.T) {
	skipOnWindows(t)
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local)
	const once = "@once 2026-11-27T10:00"
	tests := []struct {
		name        string
		now         time.Time
		catchUp     string
		command     string
		wantTrigger string
		wantStatus  string
	}{
		{"on time", at.Add(10 * time.Second), store.CatchUpOnce, "true", store.TriggerSchedule, store.StatusSuccess},
		{"fails", at.Add(10 * time.Second), store.CatchUpOnce, "exit 1", store.TriggerSchedule, store.StatusFailed},
		{"missed, catch up once", at.Add(3 * time.Hour), store.CatchUpOnce, "true", store.TriggerCatchUp, store.StatusSuccess},
		{"missed, skip", at.Add(3 * time.Hour), store.CatchUpSkip, "true", store.TriggerCatchUp, store.StatusSkipped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, st := newTestScheduler(t)
			s.now = func() time.Time { return tt.now }
			j := createJobWithSchedule(t, st, "once", once, tt.command, tt.catchUp, at)

			s.step(context.Background())
			waitIdle(t, s, j.ID)

			rs := runs(t, st, j.ID)
			if len(rs) != 1 || rs[0].Trigger != tt.wantTrigger || rs[0].Status != tt.wantStatus {
				t.Fatalf("runs = %+v, want one %s/%s", rs, tt.wantTrigger, tt.wantStatus)
			}
			// The job is paused and kept, whatever the result.
			got, err := st.GetJob(context.Background(), j.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Enabled || got.NextRunAt != nil {
				t.Errorf("job enabled=%v next=%v, want paused with no next run", got.Enabled, got.NextRunAt)
			}
			// It does not run again.
			s.step(context.Background())
			waitIdle(t, s, j.ID)
			if n := len(runs(t, st, j.ID)); n != 1 {
				t.Errorf("runs = %d after another check, want 1", n)
			}
		})
	}
}

func TestInitNextRunsSkipsPassedOnce(t *testing.T) {
	s, st := newTestScheduler(t)
	j := createJobWithSchedule(t, st, "once", "@once 2026-11-27T10:00", "true", store.CatchUpOnce, time.Now())
	if err := st.SetNextRun(context.Background(), j.ID, nil); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2026, 11, 28, 0, 0, 0, 0, time.Local) }
	if err := s.initNextRuns(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetJob(context.Background(), j.ID); got.NextRunAt != nil {
		t.Errorf("next run = %v, want none", got.NextRunAt)
	}
}
