//go:build unix

package scheduler

import (
	"context"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
	"github.com/ikawaha/acron/internal/supervise"
)

// startSupervised starts a run of the shell command line under a supervisor,
// and returns once its process runs, with the log of the run.
func startSupervised(t *testing.T, line string) (*Scheduler, *store.Store, *store.Job, string) {
	t.Helper()
	if !supervise.Supported {
		t.Skip("no supervisors here")
	}
	s, st, _ := newQueueScheduler(t)
	setSupervisor(s, os.Args[0])
	j := &store.Job{Name: "j", Schedule: schedule.MustParse("0 0 1 1 *"), Kind: store.KindCommand, Command: line,
		Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, StopGrace: time.Second}
	addJob(t, st, j)
	if _, err := s.RunNow(context.Background(), j, true); err != nil {
		t.Fatal(err)
	}
	var log string // the run records it when it ends
	wait(t, "the run started", func() bool {
		r := lastRun(t, st, j.ID)
		log = s.runner.(*Runner).logPath(j, r)
		l, err := supervise.ReadLock(log)
		return r.Status == store.StatusRunning && supervise.Alive(log) && err == nil && l.Group != 0
	})
	return s, st, j, log
}

// A run under a supervisor leaves no files of it once it ended.
func TestSupervisedFilesRemoved(t *testing.T) {
	_, st, j, _ := startSupervised(t, `sleep 0.2; echo done`)
	wait(t, "the run ended", func() bool { return lastRun(t, st, j.ID).Status != store.StatusRunning })
	r := lastRun(t, st, j.ID)
	if r.Status != store.StatusSuccess {
		t.Fatalf("run = %s %q", r.Status, r.Error)
	}
	for _, f := range supervise.Files(r.LogPath) {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s is left", f)
		}
	}
	if b, _ := os.ReadFile(r.LogPath); string(b) != "done\n" {
		t.Errorf("log = %q", b)
	}
}

// A supervisor stopped by someone else than the daemon stops its run, which
// is aborted: not stopped on purpose.
func TestSupervisorSignaled(t *testing.T) {
	_, st, j, log := startSupervised(t, `sleep 30`)
	l, err := supervise.ReadLock(log)
	if err != nil {
		t.Fatal(err)
	}
	syscall.Kill(l.Supervisor, syscall.SIGTERM)
	wait(t, "the run ended", func() bool { return lastRun(t, st, j.ID).Status != store.StatusRunning })
	if r := lastRun(t, st, j.ID); r.Status != store.StatusAborted || r.Error != errSignaled.Error() {
		t.Errorf("run = %s %q, want aborted, %q", r.Status, r.Error, errSignaled)
	}
}

// A supervisor killed tells nothing of its run, which fails, saying so.
func TestSupervisorKilled(t *testing.T) {
	_, st, j, log := startSupervised(t, `sleep 30`)
	l, err := supervise.ReadLock(log)
	if err != nil {
		t.Fatal(err)
	}
	// Without Pdeathsig (not Linux), the process goes on: it is killed here.
	t.Cleanup(func() { killGroup(l.Group) })
	syscall.Kill(l.Supervisor, syscall.SIGKILL)
	wait(t, "the run ended", func() bool { return lastRun(t, st, j.ID).Status != store.StatusRunning })
	r := lastRun(t, st, j.ID)
	if r.Status != store.StatusAborted || !strings.Contains(r.Error, "the supervisor of the run ended without telling") {
		t.Errorf("run = %s %q", r.Status, r.Error)
	}
	if runtime.GOOS == "linux" {
		wait(t, "the process killed with its supervisor", func() bool { return syscall.Kill(l.Group, 0) != nil })
	}
}
