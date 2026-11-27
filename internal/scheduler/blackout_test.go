package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// window is a blackout window from a minute before t to ten after, in the
// time zone of acron.
func window(t time.Time) (string, time.Time) {
	from := t.Add(-time.Minute).Truncate(time.Minute)
	to := t.Add(10 * time.Minute).Truncate(time.Minute)
	return from.Format("15:04") + "-" + to.Format("15:04"), to
}

func TestBlackoutWaits(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	s.now = func() time.Time { return now }
	ctx := context.Background()
	w, end := window(now)

	own := queueJob(t, st, "own", now, 1, false)
	own.Blackout = []string{w}
	if err := st.IndexJob(ctx, own.Job, store.File{Path: "own.yaml"}); err != nil {
		t.Fatal(err)
	}
	defineGroups(t, st, map[string]int{"api": 2})
	gs, _ := st.ListGroups(ctx)
	gs[0].Blackout = []string{w}
	if err := st.ReplaceGroups(ctx, gs); err != nil {
		t.Fatal(err)
	}
	member := queueJob(t, st, "member", now, 1, false, "api")
	free := queueJob(t, st, "free", now, 1, false)

	s.step(ctx)
	for _, j := range []held{own, member} {
		wt, ok := s.Queued(j.ID)
		if !ok || wt.Kind != WaitBlackout || !wt.Until.Equal(end) {
			t.Errorf("%s waits with %+v, %v; want a blackout until %s", j.Name, wt, ok, end)
		}
	}
	// A job without a window does not wait for the others'.
	wait(t, "free ran", func() bool { return lastRun(t, st, free.ID).Status == store.StatusSuccess })

	// A forced run does not wait for the window.
	forced, err := s.RunNow(ctx, own.Job, true)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, "the forced run", func() bool { r, _ := st.GetRun(ctx, forced.ID); return r.Status == store.StatusSuccess })

	now = end.Add(time.Second)
	waitIdle(t, s, own.ID)
	s.step(ctx)
	wait(t, "member ran after the window", func() bool { return lastRun(t, st, member.ID).Status == store.StatusSuccess })
}

// The deadline of a within job in a blackout window comes forward to its start.
func TestBlackoutBringsTheDeadlineForward(t *testing.T) {
	_, st, now := newQueueScheduler(t)
	ctx := context.Background()
	j := withinJob(t, st, "w")
	// It succeeded 50 minutes ago: due in 10 minutes, in a window from 5 minutes on.
	done := time.Unix(now.Add(-50*time.Minute).Unix(), 0)
	if err := st.CreateRun(ctx, &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusSuccess,
		StartedAt: done, FinishedAt: &done}); err != nil {
		t.Fatal(err)
	}
	from := now.Add(5 * time.Minute).Truncate(time.Minute)
	j.Blackout = []string{from.Format("15:04") + "-" + from.Add(30*time.Minute).Format("15:04")}
	if err := st.IndexJob(ctx, j, store.File{Path: "w.yaml"}); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanWithin(ctx, st, j)
	if err != nil || !plan.Deadline.Equal(from) {
		t.Errorf("deadline = %s, %v; want the start of the window %s", plan.Deadline, err, from)
	}
}
