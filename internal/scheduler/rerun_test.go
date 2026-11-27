package scheduler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// redefine changes the command of a job, as an edit of its file does.
func redefine(t *testing.T, st *store.Store, j *store.Job, command string) {
	t.Helper()
	j.Command = command
	if err := st.IndexJob(context.Background(), j, store.File{Path: j.Name + ".yaml"}); err != nil {
		t.Fatal(err)
	}
}

func output(t *testing.T, j *store.Job) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(j.Workdir, "out"))
	return strings.TrimSpace(string(b))
}

func TestRerunWithTheInputOfThePast(t *testing.T) {
	s, st, _ := newQueueScheduler(t)
	ctx := context.Background()
	j := &store.Job{Name: "j", Schedule: schedule.MustParse("0 0 1 1 *"), Kind: store.KindCommand, Command: "echo v1 >> out",
		Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, Weight: 1}
	addJob(t, st, j)

	first, err := s.RunNow(ctx, j, false)
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s, j.ID)
	past, _ := st.GetRun(ctx, first.ID)
	if past.Input == nil || past.Input.Command != "echo v1 >> out" || past.Input.Workdir != j.Workdir || past.Input.TimeoutSec != 60 {
		t.Fatalf("input of the run: %+v", past.Input)
	}

	// The job changes; a rerun does what the past run did, a run now what the job says now.
	redefine(t, st, j, "echo v2 >> out; echo $ACRON_RERUN_OF >> rerun")
	again, err := s.RerunNow(ctx, j, past, false)
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s, j.ID)
	got, _ := st.GetRun(ctx, again.ID)
	if got.Trigger != store.TriggerRerun || got.RerunOf != past.ID || got.Status != store.StatusSuccess || got.Input.Command != "echo v1 >> out" {
		t.Errorf("rerun: %+v", got)
	}
	if _, err := s.RunNow(ctx, j, true); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s, j.ID)
	if out := output(t, j); out != "v1\nv1\nv2" {
		t.Errorf("out:\n%s", out)
	}

	// A run that did not save its input cannot be rerun.
	old := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusSuccess, StartedAt: time.Now()}
	if err := st.CreateRun(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RerunNow(ctx, j, old, false); !errors.Is(err, ErrNoInput) {
		t.Errorf("rerun of a run without input: %v", err)
	}
}

// A run again does what the failed run did, even if the job changed since.
func TestRetryWithTheInputOfTheFailure(t *testing.T) {
	s, st, now, _ := newRetryScheduler(t)
	ctx := context.Background()
	due := now.Add(-time.Second)
	j := retryJob(t, st, *now, &due)
	redefine(t, st, j, "echo first >> out; exit 1")
	s.step(ctx)
	wait(t, "the failure", func() bool { return len(runs(t, st, j.ID)) == 2 })
	waitIdle(t, s, j.ID)

	redefine(t, st, j, "echo fixed >> out")
	*now = now.Add(time.Minute)
	s.step(ctx)
	wait(t, "the retry", func() bool { return lastRun(t, st, j.ID).Attempt == 3 })
	if out := output(t, j); out != "first\nfirst" {
		t.Errorf("out:\n%s", out)
	}
}
