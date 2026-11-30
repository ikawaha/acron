package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

func missedEvents(t *testing.T, st *store.Store) []store.Event {
	t.Helper()
	evs, err := st.Events(context.Background(), 0, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Event
	for _, e := range evs {
		if e.Kind == store.EventMissed {
			out = append(out, e)
		}
	}
	return out
}

func TestMissedRuns(t *testing.T) {
	skipOnWindows(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 30, 0, time.Local)
	s, st := newTestScheduler(t)
	s.now = func() time.Time { return now }
	// Every 5 minutes, asleep from 6:00: 6:00, 6:05, ..., 9:00 missed.
	once := createJob(t, st, "once", "true", store.CatchUpOnce, time.Date(2026, 11, 26, 6, 0, 0, 0, time.Local))
	skip := createJob(t, st, "skip", "true", store.CatchUpSkip, time.Date(2026, 11, 26, 7, 0, 0, 0, time.Local))
	onTime := createJob(t, st, "on-time", "true", store.CatchUpOnce, now.Add(-30*time.Second))

	s.step(ctx)
	waitIdle(t, s, once.ID)
	waitIdle(t, s, onTime.ID)

	r := lastRun(t, st, once.ID)
	if r.Trigger != store.TriggerCatchUp || r.Missed != 37 || r.MissedSince == nil || !r.MissedSince.Equal(time.Date(2026, 11, 26, 6, 0, 0, 0, time.Local)) {
		t.Errorf("caught up run: trigger %s, missed %d since %v", r.Trigger, r.Missed, r.MissedSince)
	}
	r = lastRun(t, st, skip.ID)
	if r.Status != store.StatusSkipped || r.Missed != 25 {
		t.Errorf("skipped run: %s, missed %d", r.Status, r.Missed)
	}
	if r := lastRun(t, st, onTime.ID); r.Trigger != store.TriggerSchedule || r.Missed != 0 || r.MissedSince != nil {
		t.Errorf("run on time: trigger %s, missed %d", r.Trigger, r.Missed)
	}
	evs := missedEvents(t, st)
	if len(evs) != 1 {
		t.Fatalf("missed events: %d", len(evs))
	}
	m := evs[0].Missed
	if m == nil || m.Jobs != 2 || m.Ran != 1 || m.Skipped != 1 || !m.AfterStart || !m.Since.Equal(time.Date(2026, 11, 26, 6, 0, 0, 0, time.Local)) || evs[0].JobName != "" {
		t.Errorf("event: %+v %+v", evs[0], m)
	}

	// Asleep again: found by a later check, not the first of the daemon.
	now = now.Add(2 * time.Hour)
	s.step(ctx)
	waitIdle(t, s, once.ID)
	evs = missedEvents(t, st)
	if len(evs) != 2 || evs[1].Missed.AfterStart || evs[1].Missed.Jobs != 3 {
		t.Fatalf("second missed event: %d %+v", len(evs), evs[len(evs)-1].Missed)
	}

	// On time again: no event.
	now = now.Add(5 * time.Minute)
	s.step(ctx)
	waitIdle(t, s, once.ID)
	if n := len(missedEvents(t, st)); n != 2 {
		t.Errorf("an event for runs on time: %d", n)
	}
}

func TestCountMissed(t *testing.T) {
	_, st := newTestScheduler(t)
	j := createJob(t, st, "j", "true", store.CatchUpOnce, time.Now())
	due := time.Date(2026, 11, 26, 6, 0, 0, 0, time.Local)
	for _, tt := range []struct {
		now  time.Time
		want int
	}{
		{due.Add(4 * time.Minute), 1},
		{due.Add(5 * time.Minute), 2},
		{due.Add(time.Hour), 13},
		{due.Add(30 * 24 * time.Hour), maxMissed},
	} {
		if got := countMissed(j, due, tt.now); got != tt.want {
			t.Errorf("countMissed(%v) = %d, want %d", tt.now.Sub(due), got, tt.want)
		}
	}
}
