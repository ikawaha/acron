package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

func TestStop(t *testing.T) {
	for name, supervisor := range supervisors() {
		t.Run(name, func(t *testing.T) { testStop(t, supervisor) })
	}
}

func testStop(t *testing.T, supervisor string) {
	ctx := context.Background()
	start := func(t *testing.T, cmd string, grace time.Duration) (*Scheduler, *store.Store, *store.Job) {
		t.Helper()
		s, st, _ := newQueueScheduler(t)
		setSupervisor(s, supervisor)
		j := &store.Job{Name: "j", Schedule: schedule.MustParse("0 0 1 1 *"), Kind: store.KindCommand, Command: cmd,
			Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, StopGrace: grace}
		addJob(t, st, j)
		if _, err := s.RunNow(ctx, j, true); err != nil {
			t.Fatal(err)
		}
		wait(t, "the run started", func() bool { return lastRun(t, st, j.ID).Status == store.StatusRunning })
		time.Sleep(100 * time.Millisecond) // the shell set its trap
		return s, st, j
	}

	t.Run("the job cleans up on SIGTERM", func(t *testing.T) {
		s, st, j := start(t, `trap 'echo bye > cleaned; exit 0' TERM; while :; do sleep 0.05; done`, 0)
		if !s.Stop(j.ID, ErrStoppedByPause) {
			t.Fatal("not running")
		}
		wait(t, "the run ended", func() bool { return lastRun(t, st, j.ID).Status != store.StatusRunning })
		r := lastRun(t, st, j.ID)
		if r.Status != store.StatusStopped || r.Error != ErrStoppedByPause.Error() {
			t.Errorf("run = %s %q, want stopped, stopped by a pause", r.Status, r.Error)
		}
		if _, err := os.Stat(filepath.Join(j.Workdir, "cleaned")); err != nil {
			t.Errorf("the job did not clean up: %v", err)
		}
	})

	t.Run("SIGKILL after stop_grace", func(t *testing.T) {
		s, st, j := start(t, `trap '' TERM; while :; do sleep 0.05; done`, time.Second)
		at := time.Now()
		s.Stop(j.ID, ErrCanceled)
		wait(t, "the run ended", func() bool { return lastRun(t, st, j.ID).Status != store.StatusRunning })
		if d := time.Since(at); d < time.Second || d > 4*time.Second {
			t.Errorf("stopped after %s, want about 1s", d)
		}
		if r := lastRun(t, st, j.ID); r.Status != store.StatusStopped || r.Error != "canceled" {
			t.Errorf("run = %s %q, want stopped, canceled", r.Status, r.Error)
		}
	})

	t.Run("not running", func(t *testing.T) {
		s, _, _ := newQueueScheduler(t)
		if s.Stop(42, ErrCanceled) {
			t.Error("stopped a job that is not running")
		}
	})
}
