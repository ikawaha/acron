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

// withinJob adds an enabled job of the schedule "within 1h" (min_interval
// 30m, retry_after 5m), with no next run, as the catalog leaves it. Its
// command fails while the file fail is in its workdir.
func withinJob(t *testing.T, st *store.Store, name string, groups ...string) *store.Job {
	t.Helper()
	j := &store.Job{
		Name: name, Schedule: schedule.MustParse("within 1h"), Kind: store.KindCommand, Command: "test ! -f fail",
		Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, Groups: groups, Weight: 1,
	}
	addJob(t, st, j)
	return j
}

func nextRun(t *testing.T, st *store.Store, id int64) *time.Time {
	t.Helper()
	j, err := st.GetJob(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j.NextRunAt
}

func TestWithinRunsAndPlans(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	s.now = func() time.Time { return now }
	ctx := context.Background()
	j := withinJob(t, st, "w")

	// Never ran: it runs at once.
	s.step(ctx)
	wait(t, "the first run", func() bool { r := runs(t, st, j.ID); return len(r) == 1 && r[0].Status == store.StatusSuccess })
	waitIdle(t, s, j.ID)
	end := *lastRun(t, st, j.ID).FinishedAt
	// The next is queued min_interval after the success.
	if n := nextRun(t, st, j.ID); n == nil || !n.Equal(end.Add(30*time.Minute)) {
		t.Fatalf("next run = %v, want %v", n, end.Add(30*time.Minute))
	}
	plan, err := PlanWithin(ctx, st, j)
	if err != nil || !plan.Deadline.Equal(end.Add(time.Hour)) {
		t.Errorf("deadline = %v, %v; want %v", plan.Deadline, err, end.Add(time.Hour))
	}

	// Before it, nothing runs, and nothing is skipped.
	now = now.Add(29 * time.Minute)
	s.step(ctx)
	if n := len(runs(t, st, j.ID)); n != 1 {
		t.Fatalf("%d runs before min_interval", n)
	}

	// A failure is run again retry_after after it.
	if err := os.WriteFile(filepath.Join(j.Workdir, "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	s.step(ctx)
	wait(t, "the failure", func() bool { return lastRun(t, st, j.ID).Status == store.StatusFailed })
	waitIdle(t, s, j.ID)
	// The runner records the real time of the end, which is before the
	// clock of the test: the plan tells the retry, the next run is now.
	failEnd := *lastRun(t, st, j.ID).FinishedAt
	if plan, err := PlanWithin(ctx, st, j); err != nil || !plan.Next.Equal(failEnd.Add(5*time.Minute)) {
		t.Errorf("plan after a failure = %+v, %v; want the next at %v", plan, err, failEnd.Add(5*time.Minute))
	}
	for _, r := range runs(t, st, j.ID) {
		if r.Status == store.StatusSkipped {
			t.Errorf("a run was skipped: %+v", r)
		}
	}
}

// A within job whose run waits is not skipped when it is due again, and its
// next run moves a within ahead until the run ends.
func TestWithinWaitsWithoutSkips(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	s.now = func() time.Time { return now }
	ctx := context.Background()
	defineGroups(t, st, map[string]int{"api": 1})
	a := queueJob(t, st, "a", now, 1, true, "api")
	s.step(ctx) // a runs
	w := withinJob(t, st, "w", "api")

	s.step(ctx)
	if _, ok := s.Queued(w.ID); !ok {
		t.Fatal("w does not wait")
	}
	if n := nextRun(t, st, w.ID); n == nil || !n.Equal(time.Unix(now.Add(time.Hour).Unix(), 0)) {
		t.Errorf("next run while queued = %v, want an hour ahead", n)
	}
	now = now.Add(2 * time.Hour) // due again, and overdue
	s.step(ctx)
	if rs := runs(t, st, w.ID); len(rs) != 1 || rs[0].Status != store.StatusQueued {
		t.Errorf("runs of w = %+v, want one queued", rs)
	}
	a.release()
	waitIdle(t, s, a.ID)
	s.step(ctx)
	wait(t, "w ran", func() bool { return lastRun(t, st, w.ID).Status == store.StatusSuccess })
}

// An overdue within run starts before a run that was queued earlier.
func TestWithinOverdueGoesFirst(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	s.now = func() time.Time { return now }
	ctx := context.Background()
	defineGroups(t, st, map[string]int{"api": 1})
	a := queueJob(t, st, "a", now, 1, true, "api")
	s.step(ctx) // a runs
	b := queueJob(t, st, "b", now, 1, false, "api")
	s.step(ctx) // b waits, without a deadline

	w := withinJob(t, st, "w", "api")
	// It last succeeded 2 hours ago: overdue.
	ago := time.Unix(now.Add(-2*time.Hour).Unix(), 0) // the store keeps seconds
	done := ago.Add(time.Minute)
	if err := st.CreateRun(ctx, &store.Run{JobID: w.ID, Trigger: store.TriggerSchedule, Status: store.StatusSuccess,
		StartedAt: ago, FinishedAt: &done}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	s.step(ctx)
	if wt, ok := s.Queued(w.ID); !ok || !wt.Deadline.Equal(done.Add(time.Hour)) {
		t.Fatalf("w waits with %+v, %v; want the deadline %v", wt, ok, done.Add(time.Hour))
	}
	a.release()
	waitIdle(t, s, a.ID)
	s.step(ctx)
	wait(t, "w ran", func() bool { return lastRun(t, st, w.ID).Status == store.StatusSuccess })
	if r := lastRun(t, st, b.ID); r.Status != store.StatusQueued {
		t.Errorf("b = %s, want still queued behind w", r.Status)
	}
	waitIdle(t, s, w.ID)
	s.step(ctx)
	wait(t, "b ran", func() bool { return lastRun(t, st, b.ID).Status == store.StatusSuccess })
}
