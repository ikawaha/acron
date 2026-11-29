package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// succeeded records n successful runs of j that took d each, before now.
func succeeded(t *testing.T, st *store.Store, j *store.Job, n int, d time.Duration, now time.Time) {
	t.Helper()
	for i := range n {
		start := now.Add(-time.Duration(i+1) * 24 * time.Hour)
		end := start.Add(d)
		if err := st.CreateRun(context.Background(), &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusSuccess, StartedAt: start, FinishedAt: &end}); err != nil {
			t.Fatal(err)
		}
	}
}

// In a backfill group, a run that is expected to keep its slots past when
// the first run with a deadline is expected to have them waits for it.
func TestLookahead(t *testing.T) {
	type runs struct {
		n int
		d time.Duration
	}
	firm := func(d time.Duration) runs { return runs{store.FirmDurationRuns, d} }
	for _, tc := range []struct {
		name     string
		slots    int           // of the group
		aWeight  int           // of the run that takes slots first
		aRuns    runs          // the past runs of a
		heavyDue time.Duration // max_wait of the run of weight 2 that waits; 0 for none
		bRuns    runs          // the past runs of b, of weight 1, which could take a free slot
		wait     bool          // whether b waits for the heavy one
	}{
		{"b is expected to end after a", 2, 1, firm(10 * time.Minute), time.Hour, firm(time.Hour), true},
		{"b is expected to end before a", 2, 1, firm(10 * time.Minute), time.Hour, firm(time.Minute), false},
		{"b has a tentative estimate", 2, 1, firm(10 * time.Minute), time.Hour, runs{store.FirmDurationRuns - 1, time.Hour}, false},
		{"b never succeeded", 2, 1, firm(10 * time.Minute), time.Hour, runs{}, false},
		{"a has a tentative estimate", 2, 1, runs{3, 10 * time.Minute}, time.Hour, firm(time.Hour), false},
		{"the heavy one has no deadline", 2, 1, firm(10 * time.Minute), 0, firm(time.Hour), false},
		{"b fits in the slots left over", 3, 2, firm(10 * time.Minute), time.Hour, firm(time.Hour), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, st, c := newLevelingScheduler(t)
			ctx := context.Background()
			setGroups(t, st, &store.Group{Name: "api", MaxConcurrent: tc.slots, Queue: store.QueueBackfill, StarveAfter: 30 * time.Minute})
			a := queueJob(t, st, "a", c.t, tc.aWeight, true, "api")
			succeeded(t, st, a.Job, tc.aRuns.n, tc.aRuns.d, c.t)
			s.step(ctx) // a takes its slots
			defer a.release()
			heavy := queueJob(t, st, "heavy", c.t, 2, false, "api")
			if tc.heavyDue > 0 {
				heavy.MaxWait = tc.heavyDue
				if err := st.IndexJob(ctx, heavy.Job, store.File{Path: "heavy.yaml"}); err != nil {
					t.Fatal(err)
				}
			}
			b := queueJob(t, st, "b", c.t, 1, true, "api")
			defer b.release()
			succeeded(t, st, b.Job, tc.bRuns.n, tc.bRuns.d, c.t)
			s.step(ctx)
			if w := waitFor(t, s, heavy.ID); w.Kind != WaitSlots {
				t.Fatalf("heavy waits for %+v, want slots", w)
			}
			if !tc.wait {
				if !s.IsRunning(b.ID) {
					t.Fatalf("b did not take the free slot: %+v", waitFor(t, s, b.ID))
				}
				return
			}
			w := waitFor(t, s, b.ID)
			if w.Kind != WaitLookahead || w.Group != "api" || w.AheadOf != "heavy" || w.AheadDeadline.IsZero() {
				t.Fatalf("b waits for %+v, want lookahead for heavy", w)
			}
			if got := w.Text("en"); got != "group api: keeps the slots for the run of heavy, due "+w.AheadDeadline.Local().Format("15:04:05")+" (lookahead)" {
				t.Errorf("text = %q", got)
			}
			// Once a ends, the heavy one takes the slots, and then b.
			a.release()
			waitIdle(t, s, a.ID)
			s.step(ctx)
			wait(t, "heavy ran", func() bool { return lastRun(t, st, heavy.ID).Status == store.StatusSuccess })
			waitIdle(t, s, heavy.ID)
			s.step(ctx)
			wait(t, "b started", func() bool { return s.IsRunning(b.ID) })
		})
	}
}

func TestLookaheadRules(t *testing.T) {
	now := time.Now()
	g := &store.Group{Name: "api", MaxConcurrent: 2, Queue: store.QueueBackfill, StarveAfter: 30 * time.Minute}
	groups := map[string]*store.Group{"api": g}
	job := &store.Job{Name: "b", Groups: []string{"api"}, Weight: 1}
	queued := now.Add(-time.Minute)
	run := &store.Run{QueuedAt: &queued}
	reserved := func(extra int) map[string]*reservation {
		return map[string]*reservation{"api": {job: "heavy", deadline: now.Add(time.Hour), at: now.Add(10 * time.Minute), extra: extra}}
	}
	if w, ok := lookahead(job, run, time.Hour, groups, reserved(0), now); ok || w.Kind != WaitLookahead {
		t.Errorf("a long run past the reservation: %+v, %v", w, ok)
	}
	if _, ok := lookahead(job, run, 10*time.Minute, groups, reserved(0), now); !ok {
		t.Error("a run that ends when the reserved one starts waits")
	}
	// The left-over slots are taken by the first that uses them.
	res := reserved(1)
	if _, ok := lookahead(job, run, time.Hour, groups, res, now); !ok || res["api"].extra != 0 {
		t.Errorf("the first in the left-over slot: %v, extra %d", ok, res["api"].extra)
	}
	if _, ok := lookahead(job, run, time.Hour, groups, res, now); ok {
		t.Error("a second run took the left-over slot taken already")
	}
	// A run that waited starve_after is no longer held back.
	long := now.Add(-30 * time.Minute)
	if _, ok := lookahead(job, &store.Run{QueuedAt: &long}, time.Hour, groups, reserved(0), now); !ok {
		t.Error("a starving run waits for the reservation")
	}
}
