package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/store"
)

func newTestService(t *testing.T, now time.Time) (*Service, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sched := scheduler.New(st, &scheduler.Runner{LogDir: filepath.Join(dir, "logs"), Log: log}, log)
	jobs := filepath.Join(dir, "jobs")
	if err := os.Mkdir(jobs, 0o700); err != nil {
		t.Fatal(err)
	}
	s := New(st, catalog.New(jobs, st, log), sched, Options{LogDir: filepath.Join(dir, "logs")})
	s.now = func() time.Time { return now }
	return s, st
}

func onceSpec(t *testing.T, schedule string) *genjobs.JobSpec {
	return &genjobs.JobSpec{
		Name: "once", Schedule: schedule, Kind: store.KindCommand, Command: ptr("true"), Workdir: t.TempDir(),
		TimeoutMinutes: 30, CatchUp: store.CatchUpOnce,
	}
}

func ptr[T any](v T) *T { return &v }

func isBadRequest(err error) bool {
	var se interface{ GoaErrorName() string }
	return errors.As(err, &se) && se.GoaErrorName() == "bad_request"
}

func TestCreateOnce(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	ctx := context.Background()

	t.Run("in the future", func(t *testing.T) {
		s, _ := newTestService(t, now)
		j, err := s.Create(ctx, onceSpec(t, "@once 2026-11-27 10:00"))
		if err != nil {
			t.Fatal(err)
		}
		if j.Schedule != "@once 2026-11-27T10:00" {
			t.Errorf("schedule = %q, want the canonical form", j.Schedule)
		}
		if j.NextRunAt == nil || *j.NextRunAt != formatTime(time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local)) {
			t.Errorf("next run = %v", j.NextRunAt)
		}
	})

	for _, paused := range []bool{false, true} {
		s, _ := newTestService(t, now)
		spec := onceSpec(t, "@once 2026-11-26T11:00")
		spec.Paused = paused
		if _, err := s.Create(ctx, spec); !isBadRequest(err) {
			t.Errorf("passed time, paused=%v: err = %v, want bad_request", paused, err)
		}
	}
}

func TestOnceState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	ctx := context.Background()
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local)
	s, st := newTestService(t, at.Add(-time.Hour))
	spec := onceSpec(t, "@once 2026-11-27T10:00")
	spec.Command = ptr("exit 1")
	if _, err := s.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	j, _ := st.GetJobByName(ctx, "once")

	// The run on schedule fails: the job is paused, and failing.
	record := func(trigger, status string) {
		t.Helper()
		r := &store.Run{JobID: j.ID, Trigger: trigger, Status: status, StartedAt: at}
		var err error
		if trigger == store.TriggerManual {
			err = st.CreateRun(ctx, r)
		} else {
			err = st.CreateRunAndAdvance(ctx, r, nil) // the once schedule ends: the job is paused
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	s.now = func() time.Time { return at.Add(time.Minute) }
	record(store.TriggerSchedule, store.StatusFailed)
	state := func() string {
		t.Helper()
		got, err := s.Get(ctx, &genjobs.GetPayload{Name: "once", Runs: 1})
		if err != nil {
			t.Fatal(err)
		}
		return got.Job.State
	}
	if got := state(); got != stateFailing {
		t.Errorf("after a failed run: state = %s, want failing", got)
	}

	// It cannot be resumed: its time has passed.
	if _, err := s.Resume(ctx, &genjobs.ResumePayload{Name: "once"}); !isBadRequest(err) {
		t.Errorf("resume: err = %v, want bad_request", err)
	}

	// Run again by hand, it succeeds: done.
	record(store.TriggerManual, store.StatusSuccess)
	if got := state(); got != stateDone {
		t.Errorf("after a manual run: state = %s, want done", got)
	}

	// A new time, then resume: it is scheduled again.
	if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "once", Schedule: ptr("@once 2026-11-28T10:00")}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Resume(ctx, &genjobs.ResumePayload{Name: "once"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.NextRunAt == nil || got.State == stateDone {
		t.Errorf("after a new time: %+v", got)
	}
}
