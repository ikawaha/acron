package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// clock lets a test move the time of the scheduler.
type clock struct{ t time.Time }

func (c *clock) now() time.Time                { return c.t }
func (c *clock) add(d time.Duration) time.Time { c.t = c.t.Add(d); return c.t }

func newLevelingScheduler(t *testing.T) (*Scheduler, *store.Store, *clock) {
	t.Helper()
	s, st, now := newQueueScheduler(t)
	c := &clock{now}
	s.now = c.now
	return s, st, c
}

func setGroups(t *testing.T, st *store.Store, gs ...*store.Group) {
	t.Helper()
	for _, g := range gs {
		g.FileHash = g.Name
	}
	if err := st.ReplaceGroups(context.Background(), gs); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, s *Scheduler, jobID int64) Wait {
	t.Helper()
	w, ok := s.Queued(jobID)
	if !ok {
		t.Fatalf("job %d is not queued", jobID)
	}
	return w
}

func TestMinGap(t *testing.T) {
	s, st, c := newLevelingScheduler(t)
	ctx := context.Background()
	setGroups(t, st, &store.Group{Name: "api", MaxConcurrent: 2, MinGap: 30 * time.Second})
	a := queueJob(t, st, "a", c.t, 1, false, "api")
	b := queueJob(t, st, "b", c.t, 1, false, "api")
	s.step(ctx)
	wait(t, "a ran", func() bool { return lastRun(t, st, a.ID).Status == store.StatusSuccess })
	waitIdle(t, s, a.ID)

	w := waitFor(t, s, b.ID)
	if w.Kind != WaitMinGap || !w.Until.Equal(c.t.Add(30*time.Second)) { // a started at c.t
		t.Fatalf("b waits for %+v, want min_gap until 30s later", w)
	}
	if got := s.wakeAt; !got.Equal(w.Until) {
		t.Errorf("the scheduler wakes at %v, want %v", got, w.Until)
	}
	c.add(29 * time.Second)
	s.step(ctx)
	if _, ok := s.Queued(b.ID); !ok {
		t.Fatal("b started before min_gap was over")
	}
	c.add(time.Second)
	s.step(ctx)
	wait(t, "b ran", func() bool { return lastRun(t, st, b.ID).Status == store.StatusSuccess })
}

func TestCooldown(t *testing.T) {
	s, st, c := newLevelingScheduler(t)
	ctx := context.Background()
	setGroups(t, st, &store.Group{Name: "api", MaxConcurrent: 1, Cooldown: time.Minute})
	a := queueJob(t, st, "a", c.t, 1, true, "api")
	b := queueJob(t, st, "b", c.t, 1, false, "api")
	s.step(ctx)
	c.add(10 * time.Second) // a runs for 10 seconds
	a.release()
	waitIdle(t, s, a.ID)
	s.step(ctx)
	w := waitFor(t, s, b.ID)
	if w.Kind != WaitCooldown || !w.Until.Equal(c.t.Add(time.Minute)) {
		t.Fatalf("b waits for %+v, want cooldown until a minute after a ended", w)
	}
	c.add(time.Minute)
	s.step(ctx)
	wait(t, "b ran", func() bool { return lastRun(t, st, b.ID).Status == store.StatusSuccess })
}

func TestMaxWait(t *testing.T) {
	s, st, c := newLevelingScheduler(t)
	ctx := context.Background()
	setGroups(t, st, &store.Group{Name: "api", MaxConcurrent: 1})
	a := queueJob(t, st, "a", c.t, 1, true, "api")
	s.step(ctx) // a takes the slot
	b := queueJob(t, st, "b", c.t, 1, false, "api")
	b.MaxWait = 5 * time.Minute
	if err := st.IndexJob(ctx, b.Job, store.File{Path: "b.yaml"}); err != nil {
		t.Fatal(err)
	}
	s.step(ctx)
	queued := lastRun(t, st, b.ID)
	// The queue counts in whole seconds.
	if w := waitFor(t, s, b.ID); !w.Deadline.Equal(queued.QueuedAt.Add(5 * time.Minute)) {
		t.Errorf("deadline of b = %v, want 5m after %v", w.Deadline, queued.QueuedAt)
	}
	c.add(5 * time.Minute)
	s.step(ctx)
	if r := lastRunOf(t, st, b.ID, queued.ID); r.Status != store.StatusSkipped || r.Error != "waited longer than max_wait (5m0s)" {
		t.Errorf("run of b = %s %q, want skipped for max_wait", r.Status, r.Error)
	}
	if _, ok := s.Queued(b.ID); ok {
		t.Error("b is still marked as queued")
	}
	a.release()
	waitIdle(t, s, a.ID)
}

// The run with the nearest deadline starts first, before one queued earlier.
func TestEarliestDeadlineFirst(t *testing.T) {
	s, st, c := newLevelingScheduler(t)
	ctx := context.Background()
	setGroups(t, st, &store.Group{Name: "api", MaxConcurrent: 1})
	a := queueJob(t, st, "a", c.t, 1, true, "api")
	s.step(ctx)
	b := queueJob(t, st, "b", c.t, 1, true, "api") // no max_wait
	s.step(ctx)
	c.add(time.Second)
	cj := queueJob(t, st, "c", c.t, 1, true, "api")
	cj.MaxWait = 10 * time.Minute
	if err := st.IndexJob(ctx, cj.Job, store.File{Path: "c.yaml"}); err != nil {
		t.Fatal(err)
	}
	s.step(ctx)
	a.release()
	waitIdle(t, s, a.ID)
	s.step(ctx)
	if !s.IsRunning(cj.ID) || s.IsRunning(b.ID) {
		t.Errorf("running: b %v, c %v; want c, whose deadline is nearer", s.IsRunning(b.ID), s.IsRunning(cj.ID))
	}
	cj.release()
	waitIdle(t, s, cj.ID)
	s.step(ctx)
	wait(t, "b started", func() bool { return s.IsRunning(b.ID) })
	b.release()
	waitIdle(t, s, b.ID)
}

func TestBackfill(t *testing.T) {
	s, st, c := newLevelingScheduler(t)
	ctx := context.Background()
	setGroups(t, st, &store.Group{Name: "api", MaxConcurrent: 2, Queue: store.QueueBackfill, StarveAfter: 30 * time.Minute})
	a := queueJob(t, st, "a", c.t, 1, true, "api")
	s.step(ctx) // a takes 1 of 2
	heavy := queueJob(t, st, "b-heavy", c.t, 2, false, "api")
	light := queueJob(t, st, "c-light", c.t, 1, true, "api")
	s.step(ctx)
	if w := waitFor(t, s, heavy.ID); w.Kind != WaitSlots {
		t.Errorf("heavy waits for %+v", w)
	}
	// backfill: the light one takes the free slot, past the heavy one.
	if !s.IsRunning(light.ID) {
		t.Fatal("the light run did not overtake the heavy one")
	}
	light.release()
	wait(t, "light ended", func() bool { return !s.IsRunning(light.ID) }) // a still runs

	// Once the heavy one waited starve_after, it is no longer overtaken.
	c.add(30 * time.Minute)
	late := queueJob(t, st, "d-late", c.t, 1, false, "api")
	s.step(ctx)
	if w := waitFor(t, s, late.ID); w.Kind != WaitBehind {
		t.Errorf("late waits for %+v, want behind the starving heavy one", w)
	}
	a.release()
	waitIdle(t, s, a.ID)
	s.step(ctx)
	wait(t, "heavy ran", func() bool { return lastRun(t, st, heavy.ID).Status == store.StatusSuccess })
	waitIdle(t, s, heavy.ID)
	s.step(ctx)
	wait(t, "late ran", func() bool { return lastRun(t, st, late.ID).Status == store.StatusSuccess })
}

func TestWaitText(t *testing.T) {
	until := time.Date(2026, 11, 26, 10, 5, 30, 0, time.Local)
	for _, tc := range []struct {
		w      Wait
		ja, en string
	}{
		{Wait{Kind: WaitSlots, Group: "api", Used: 1, Max: 1}, "グループ api: slot 1 / 1 使用中", "group api: 1 of 1 slots in use"},
		{Wait{Kind: WaitMinGap, Group: "api", Until: until}, "グループ api: 起動の間隔（min_gap）が 10:05:30 まで空いていません", "group api: min_gap until 10:05:30"},
		{Wait{}, "", ""},
	} {
		if got := tc.w.Text("ja"); got != tc.ja {
			t.Errorf("ja: %q, want %q", got, tc.ja)
		}
		if got := tc.w.Text("en"); got != tc.en {
			t.Errorf("en: %q, want %q", got, tc.en)
		}
	}
}
