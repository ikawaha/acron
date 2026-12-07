//go:build unix

package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
	"github.com/ikawaha/acron/internal/supervise"
)

// leftRun is what a daemon before leaves: a run recorded as running, whose
// process goes on under a supervisor (this test binary) that the daemon
// started, and then went away from. It returns the run and its log.
func leftRun(t *testing.T, s *Scheduler, st *store.Store, j *store.Job) (*store.Run, string) {
	t.Helper()
	ctx := context.Background()
	started := time.Now()
	r := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusRunning, StartedAt: started}
	if err := st.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(s.runner.(*Runner).LogDir, strconv.FormatInt(j.ID, 10), strconv.FormatInt(r.ID, 10)+".log")
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	spec := &supervise.Spec{Path: "/bin/sh", Args: []string{"/bin/sh", "-c", j.Command}, Dir: j.Workdir, Log: log,
		Timeout: time.Duration(j.TimeoutSec) * time.Second, Grace: time.Second}
	path, err := supervise.Prepare(spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	sup := supervise.Command(os.Args[0], path, os.Environ())
	if err := sup.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { sup.Wait(); close(reaped) }() // only reaps it: no daemon reads it
	t.Cleanup(func() {
		if l, err := supervise.ReadLock(log); err == nil {
			killGroup(l.Group)
		}
		sup.Process.Kill()
		<-reaped
	})
	// A short process may be over before the supervisor is seen.
	wait(t, "the supervisor runs", func() bool {
		_, err := os.Stat(supervise.ExitPath(log))
		l, lerr := supervise.ReadLock(log)
		return supervise.Alive(log) && lerr == nil && l.Group != 0 || err == nil
	})
	return r, log
}

func sleeper(t *testing.T, st *store.Store, name, line string, groups ...string) *store.Job {
	t.Helper()
	j := &store.Job{Name: name, Schedule: schedule.MustParse("0 0 1 1 *"), Kind: store.KindCommand, Command: line,
		Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, Groups: groups, Weight: 1, StopGrace: time.Second}
	addJob(t, st, j)
	return j
}

// A run going on under its supervisor is taken back: it holds its slots,
// and is recorded when it ends, with its output; the files of its
// supervisor go.
func TestTakeBackRunning(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	setSupervisor(s, os.Args[0])
	ctx := context.Background()
	defineGroups(t, st, map[string]int{"api": 1})
	j := sleeper(t, st, "left", `sleep 1; echo done`, "api")
	r, log := leftRun(t, s, st, j)
	other := queueJob(t, st, "other", now, 1, false, "api")

	if err := s.takeBack(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.IsRunning(j.ID) {
		t.Fatal("the run is not taken back")
	}
	s.step(ctx)
	if got := queuedReason(t, s, other.ID); got != "group api: 1 of 1 slots in use" {
		t.Errorf("other waits because %q", got)
	}
	// The files go once the run is recorded, before its slot does.
	waitIdle(t, s, j.ID)
	got := lastRun(t, st, j.ID)
	if got.ID != r.ID || got.Status != store.StatusSuccess || got.ExitCode == nil || *got.ExitCode != 0 || got.LogPath != log {
		t.Errorf("run = %+v", got)
	}
	if b, _ := os.ReadFile(log); string(b) != "done\n" {
		t.Errorf("log = %q", b)
	}
	for _, f := range supervise.Files(log) {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s is left", f)
		}
	}
	s.step(ctx)
	wait(t, "other ran", func() bool { return lastRun(t, st, other.ID).Status == store.StatusSuccess })
}

// A run whose process ended while no daemon ran is recorded as it ended,
// at the time it ended.
func TestTakeBackEnded(t *testing.T) {
	s, st, _ := newQueueScheduler(t)
	setSupervisor(s, os.Args[0])
	j := sleeper(t, st, "left", `echo done; exit 3`)
	_, log := leftRun(t, s, st, j)
	wait(t, "the process ended", func() bool { return !supervise.Alive(log) })
	e, err := supervise.ReadExit(log)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.takeBack(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := lastRun(t, st, j.ID)
	if got.Status != store.StatusFailed || got.ExitCode == nil || *got.ExitCode != 3 || got.FinishedAt == nil || !got.FinishedAt.Equal(e.FinishedAt.Truncate(time.Second)) {
		t.Errorf("run = %+v, want failed with 3 at %s", got, e.FinishedAt)
	}
	if s.IsRunning(j.ID) {
		t.Error("an ended run is running")
	}
	if _, err := os.Stat(supervise.ExitPath(log)); err == nil {
		t.Error("the files of the supervisor are left")
	}
}

// A run taken back is stopped as one this daemon started.
func TestCancelTakenBack(t *testing.T) {
	s, st, _ := newQueueScheduler(t)
	setSupervisor(s, os.Args[0])
	j := sleeper(t, st, "left", `sleep 30`)
	leftRun(t, s, st, j)
	if err := s.takeBack(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !s.Stop(j.ID, ErrCanceled) {
		t.Fatal("not running")
	}
	wait(t, "the run ended", func() bool { return lastRun(t, st, j.ID).Status != store.StatusRunning })
	if got := lastRun(t, st, j.ID); got.Status != store.StatusStopped || got.Error != "canceled" {
		t.Errorf("run = %s %q, want stopped, canceled", got.Status, got.Error)
	}
}

// The daemon stops, leaving the runs under supervisors for the next: they go
// on, recorded as running; unless a stop asks for them to stop.
func TestShutdownKeepsRuns(t *testing.T) {
	start := func(t *testing.T) (*Scheduler, *store.Store, *store.Job, string) {
		t.Helper()
		s, st, _ := newQueueScheduler(t)
		setSupervisor(s, os.Args[0])
		j := sleeper(t, st, "j", `sleep 30`)
		if _, err := s.RunNow(context.Background(), j, true); err != nil {
			t.Fatal(err)
		}
		var log string
		wait(t, "the run started", func() bool {
			r := lastRun(t, st, j.ID)
			log = s.runner.(*Runner).logPath(j, r)
			l, err := supervise.ReadLock(log)
			return r.Status == store.StatusRunning && supervise.Alive(log) && err == nil && l.Group != 0
		})
		return s, st, j, log
	}

	t.Run("kept", func(t *testing.T) {
		s, st, j, log := start(t)
		t.Cleanup(func() { // the next daemon would take it back
			if l, err := supervise.ReadLock(log); err == nil {
				killGroup(l.Group)
				killProcess(l.Supervisor)
			}
		})
		at := time.Now()
		s.shutdown()
		if d := time.Since(at); d > time.Second {
			t.Errorf("the shutdown took %s", d)
		}
		time.Sleep(200 * time.Millisecond)
		if !supervise.Alive(log) {
			t.Error("the supervisor did not go on")
		}
		if r := lastRun(t, st, j.ID); r.Status != store.StatusRunning {
			t.Errorf("run = %s %q, want running", r.Status, r.Error)
		}
		// When its supervisor ends now, this daemon records nothing: the
		// next one does, from what the supervisor wrote.
		l, err := supervise.ReadLock(log)
		if err != nil {
			t.Fatal(err)
		}
		stopProcess(l.Supervisor)
		wait(t, "the supervisor ended", func() bool { return !supervise.Alive(log) })
		waitIdle(t, s, j.ID)
		time.Sleep(200 * time.Millisecond)
		if r := lastRun(t, st, j.ID); r.Status != store.StatusRunning {
			t.Errorf("run = %s %q after its supervisor ended, want running for the next daemon", r.Status, r.Error)
		}
		if _, err := supervise.ReadExit(log); err != nil {
			t.Errorf("the exit of the supervisor is gone: %v", err)
		}
	})

	t.Run("stopped when asked", func(t *testing.T) {
		s, st, j, log := start(t)
		s.KeepRuns(false, time.Now().Add(time.Minute))
		s.shutdown()
		if supervise.Alive(log) {
			t.Error("the supervisor goes on")
		}
		if r := lastRun(t, st, j.ID); r.Status != store.StatusAborted || r.Error != store.ErrorAbortedWhileRunning {
			t.Errorf("run = %s %q, want aborted", r.Status, r.Error)
		}
	})

	t.Run("an old ask to stop", func(t *testing.T) {
		s, _, _, log := start(t)
		t.Cleanup(func() {
			if l, err := supervise.ReadLock(log); err == nil {
				killGroup(l.Group)
				killProcess(l.Supervisor)
			}
		})
		s.KeepRuns(false, time.Now().Add(-time.Second))
		s.shutdown()
		if !supervise.Alive(log) {
			t.Error("the supervisor did not go on")
		}
	})
}

// A run of a process for each item is not kept: the daemon runs its items.
// Left over, it is aborted, and its supervisor stopped.
func TestPerItemNotKept(t *testing.T) {
	s, st, _ := newQueueScheduler(t)
	setSupervisor(s, os.Args[0])
	r := s.runner.(*Runner)
	perItem := &store.Run{Input: &store.Input{PerItem: true, Items: []store.Item{{Key: "a"}}}}
	if r.Keeps(perItem) || !r.Keeps(&store.Run{}) {
		t.Errorf("keeps a run per item %v, a run %v", r.Keeps(perItem), r.Keeps(&store.Run{}))
	}
	j := sleeper(t, st, "left", `sleep 30`)
	run, log := leftRun(t, s, st, j)
	if err := st.SetRunInput(context.Background(), run.ID, perItem.Input); err != nil {
		t.Fatal(err)
	}
	if err := s.takeBack(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lastRun(t, st, j.ID); got.Status != store.StatusAborted {
		t.Errorf("run = %s, want aborted", got.Status)
	}
	wait(t, "the supervisor stopped", func() bool { return !supervise.Alive(log) })
}
