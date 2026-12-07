//go:build unix

package scheduler

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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

// nextScheduler is the scheduler of a daemon started again on the store and
// the logs of s, with a supervisor.
func nextScheduler(t *testing.T, s *Scheduler, st *store.Store) *Scheduler {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	next := New(st, &Runner{LogDir: s.runner.(*Runner).LogDir, Log: log, Supervisor: os.Args[0]}, log)
	t.Cleanup(func() { next.KeepRuns(false, time.Now().Add(time.Minute)); next.shutdown() })
	return next
}

// perItemJob is a job whose check finds the items a, b and c, and which runs
// a process for each, a second long, that writes its key to the file got.
func perItemJob(t *testing.T, st *store.Store) *store.Job {
	t.Helper()
	j := checkJob(t, st, &store.Check{Dedupe: true, DedupeTTL: time.Hour, MaxItems: 10, MaxItemAttempts: 3, Mode: store.CheckPerItem})
	j.Command = `sleep 1; echo "$ACRON_ITEM_KEY" >> got; echo "item $ACRON_ITEM_KEY"`
	j.StopGrace = time.Second
	if err := st.IndexJob(context.Background(), j, store.File{Path: "c.yaml"}); err != nil {
		t.Fatal(err)
	}
	write(t, j.Workdir, "items", "a\nb\nc\n")
	return j
}

// A run of a process for each item goes on across a restart: the daemon
// stops while the process of an item runs, and the next takes it back,
// waits for that item, and runs the items left.
func TestPerItemTakenBack(t *testing.T) {
	s, st, _ := newQueueScheduler(t)
	setSupervisor(s, os.Args[0])
	ctx := context.Background()
	j := perItemJob(t, st)
	if _, err := s.RunNow(ctx, j, true); err != nil {
		t.Fatal(err)
	}
	var log string
	wait(t, "the second item runs", func() bool {
		r := lastRun(t, st, j.ID)
		log = s.runner.(*Runner).logPath(j, r)
		p, err := readProgress(log)
		return err == nil && p.Next == 1 && p.Running && supervise.Alive(log)
	})
	s.shutdown() // keeps the run
	if r := lastRun(t, st, j.ID); r.Status != store.StatusRunning {
		t.Fatalf("run = %s %q, want running", r.Status, r.Error)
	}

	next := nextScheduler(t, s, st)
	if err := next.takeBack(ctx); err != nil {
		t.Fatal(err)
	}
	// The items and the files are done with once the run gives back its slot.
	waitIdle(t, next, j.ID)
	if r := lastRun(t, st, j.ID); r.Status != store.StatusSuccess {
		t.Errorf("run = %s %q", r.Status, r.Error)
	}
	doneItems(t, st, j.ID, "a", "b", "c")
	if got, _ := os.ReadFile(filepath.Join(j.Workdir, "got")); string(got) != "a\nb\nc\n" {
		t.Errorf("the job got:\n%s", got)
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "item b\n== item 3 of 3: c\nitem c\n") {
		t.Errorf("log:\n%s", b)
	}
	for _, f := range append(supervise.Files(log), progressPath(log)) {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s is left", f)
		}
	}
}

// doneItems checks that the items of keys, and those only, are done.
func doneItems(t *testing.T, st *store.Store, jobID int64, keys ...string) {
	t.Helper()
	seen, err := st.SeenItems(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	var done []string
	for k, it := range seen {
		if it.Status == store.ItemDone {
			done = append(done, k)
		}
	}
	slices.Sort(done)
	if !slices.Equal(done, keys) {
		t.Errorf("done items %v, want %v", done, keys)
	}
}

// leftItems records a run of a process for each item of a and b as a daemon
// before left it, with its progress p.
func leftItems(t *testing.T, s *Scheduler, st *store.Store, p *itemProgress) (*store.Job, *store.Run, string) {
	t.Helper()
	ctx := context.Background()
	j := perItemJob(t, st)
	in := &store.Input{Kind: j.Kind, Command: j.Command, Workdir: j.Workdir, TimeoutSec: j.TimeoutSec, CheckCommand: j.Check.Command, PerItem: true,
		Items: []store.Item{{Key: "a", Line: "a"}, {Key: "b", Line: "b"}}}
	r := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusRunning, StartedAt: time.Now(), Input: in}
	if err := st.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunInput(ctx, r.ID, in); err != nil {
		t.Fatal(err)
	}
	log := s.runner.(*Runner).logPath(j, r)
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeProgress(log, p); err != nil {
		t.Fatal(err)
	}
	return j, r, log
}

// Left between two items, the run goes on with the next.
func TestPerItemLeftBetweenItems(t *testing.T) {
	s, st, _ := newQueueScheduler(t)
	setSupervisor(s, os.Args[0])
	j, _, _ := leftItems(t, s, st, &itemProgress{Next: 1, Done: []string{"a"}})
	if err := s.takeBack(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s, j.ID)
	if r := lastRun(t, st, j.ID); r.Status != store.StatusSuccess {
		t.Errorf("run = %s %q", r.Status, r.Error)
	}
	doneItems(t, st, j.ID, "a", "b")
	if got, _ := os.ReadFile(filepath.Join(j.Workdir, "got")); string(got) != "b\n" {
		t.Errorf("the job got %q, want b only", got)
	}
}

// Left with the supervisor of its item gone, or with no progress (a daemon
// that ran the processes itself), the run is aborted.
func TestPerItemGone(t *testing.T) {
	s, st, _ := newQueueScheduler(t)
	setSupervisor(s, os.Args[0])
	j, _, _ := leftItems(t, s, st, &itemProgress{Next: 1, Running: true, Done: []string{"a"}})
	k, _, log := leftItems(t, s, st, &itemProgress{})
	os.Remove(progressPath(log))
	if err := s.takeBack(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{j.ID, k.ID} {
		if r := lastRun(t, st, id); r.Status != store.StatusAborted {
			t.Errorf("job %d: run = %s %q, want aborted", id, r.Status, r.Error)
		}
	}
	if r := s.runner.(*Runner); !r.Keeps(&store.Run{Input: &store.Input{PerItem: true, Items: []store.Item{{Key: "a"}}}}) {
		t.Error("a run per item under supervisors is not kept")
	}
}
