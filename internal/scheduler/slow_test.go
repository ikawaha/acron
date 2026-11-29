package scheduler

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// TestCheckSlow: a running run much longer than usual is told of once; not
// by a tentative estimate, nor for a quiet job.
func TestCheckSlow(t *testing.T) {
	ctx := context.Background()
	s, st := newTestScheduler(t)
	now := time.Now().Truncate(time.Second)
	s.now = func() time.Time { return now }
	job := func(name string, successes int, quiet bool) *store.Job {
		t.Helper()
		j := createJob(t, st, name, "true", store.CatchUpOnce, now.Add(time.Hour))
		if quiet {
			j.Quiet = true
			if err := st.IndexJob(ctx, j, store.File{Path: name + ".yaml"}); err != nil {
				t.Fatal(err)
			}
		}
		for i := range successes {
			start := now.Add(-time.Duration(i+2) * time.Hour)
			end := start.Add(time.Minute)
			if err := st.CreateRun(ctx, &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusSuccess, StartedAt: start, FinishedAt: &end}); err != nil {
				t.Fatal(err)
			}
		}
		return j
	}
	running := func(j *store.Job, took time.Duration) *store.Run {
		t.Helper()
		r := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusRunning, StartedAt: now.Add(-took)}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	slowEvents := func() []store.Event {
		t.Helper()
		evs, err := st.Events(ctx, 0, time.Time{}, 100)
		if err != nil {
			t.Fatal(err)
		}
		var out []store.Event
		for _, e := range evs {
			if e.Kind == store.EventSlow {
				out = append(out, e)
			}
		}
		return out
	}

	// The runs usually take 1m: told of past max(2m, 6m) = 6m.
	slow := running(job("slow", 10, false), 7*time.Minute)
	// Started 7m ago by the wall clock, but the machine slept: by the
	// monotonic clock of its slot, it ran for a moment only.
	slept := job("slept", 10, false)
	running(slept, 7*time.Minute)
	s.running[slept.ID] = &slot{since: now.Add(-7 * time.Minute), mono: time.Now()}
	late := running(job("late", 10, false), 5*time.Minute) // not past 6m yet
	running(job("tentative", 9, false), time.Hour)
	running(job("quiet", 10, true), time.Hour)
	running(job("new", 0, false), time.Hour)

	s.checkSlow(ctx)
	s.checkSlow(ctx) // once each
	evs := slowEvents()
	if len(evs) != 1 || evs[0].RunID != slow.ID || !strings.Contains(evs[0].Error, "still running after 7m (usually 1m") {
		t.Fatalf("slow events = %+v", evs)
	}

	// Later, the other one is past it too.
	now = now.Add(2 * time.Minute)
	s.checkSlow(ctx)
	if evs := slowEvents(); len(evs) != 2 || evs[0].RunID != late.ID && evs[1].RunID != late.ID {
		t.Fatalf("slow events after 2m = %+v", evs)
	}

	// Told of before a restart: not again.
	s2 := New(st, s.runner, s.log)
	s2.now = s.now
	s2.running[slept.ID] = s.running[slept.ID]
	s2.checkSlow(ctx)
	if evs := slowEvents(); len(evs) != 2 {
		t.Errorf("after a restart: %d slow events", len(evs))
	}
}

func TestDurationEstimate(t *testing.T) {
	e := store.EstimateDurations([]time.Duration{time.Minute, 2 * time.Minute, 3 * time.Minute})
	if e.Median != 2*time.Minute || e.P90 != 3*time.Minute || !e.Tentative() {
		t.Errorf("estimate = %+v", e)
	}
	if got := e.LongAfter(); got != 8*time.Minute { // p90 + 5m beats 2 × p90
		t.Errorf("LongAfter = %s", got)
	}
	if got := (store.DurationEstimate{P90: time.Hour}).LongAfter(); got != 2*time.Hour {
		t.Errorf("LongAfter of an hour = %s", got)
	}
	if got := e.ShortBefore(); got != 12*time.Second {
		t.Errorf("ShortBefore = %s", got)
	}
	if got := (store.DurationEstimate{Median: 30 * time.Second}).ShortBefore(); got != 0 {
		t.Errorf("ShortBefore of a short job = %s", got)
	}
}
