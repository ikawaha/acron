package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// held is a job that runs until release is called.
type held struct {
	*store.Job
	t *testing.T
}

// release lets the run of a held job end.
func (h held) release() {
	if err := os.WriteFile(filepath.Join(h.Workdir, "go"), nil, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// queueJob adds a job in groups, due at now. A held job runs until released.
func queueJob(t *testing.T, st *store.Store, name string, now time.Time, weight int, hold bool, groups ...string) held {
	t.Helper()
	cmd := "true"
	if hold {
		cmd = "while [ ! -f go ]; do sleep 0.02; done"
	}
	due := now.Add(-time.Second)
	j := &store.Job{
		// Due once in a test: the next time is a year away, however the test moves its clock.
		Name: name, Schedule: schedule.MustParse("0 0 1 1 *"), Kind: store.KindCommand, Command: cmd, Workdir: t.TempDir(),
		TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, NextRunAt: &due, Groups: groups, Weight: weight,
	}
	addJob(t, st, j)
	return held{j, t}
}

func defineGroups(t *testing.T, st *store.Store, slots map[string]int) {
	t.Helper()
	var gs []*store.Group
	for name, n := range slots {
		gs = append(gs, &store.Group{Name: name, MaxConcurrent: n, FileHash: name})
	}
	if err := st.ReplaceGroups(context.Background(), gs); err != nil {
		t.Fatal(err)
	}
}

func newQueueScheduler(t *testing.T) (*Scheduler, *store.Store, time.Time) {
	t.Helper()
	skipOnWindows(t)
	s, st := newTestScheduler(t)
	now := time.Now().Round(0)
	s.now = func() time.Time { return now }
	t.Cleanup(s.shutdown)
	return s, st, now
}

// wait polls until cond holds.
func wait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func lastRun(t *testing.T, st *store.Store, jobID int64) *store.Run {
	t.Helper()
	rs := runs(t, st, jobID)
	if len(rs) == 0 {
		t.Fatalf("job %d has no runs", jobID)
	}
	return rs[0]
}

func queuedReason(t *testing.T, s *Scheduler, jobID int64) string {
	t.Helper()
	w, ok := s.Queued(jobID)
	if !ok {
		t.Fatalf("job %d is not queued", jobID)
	}
	return w.Text("en")
}

func TestQueueWaitsForSlots(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	ctx := context.Background()
	defineGroups(t, st, map[string]int{"api": 1})
	a := queueJob(t, st, "a", now, 1, true, "api")
	b := queueJob(t, st, "b", now, 1, false, "api")
	free := queueJob(t, st, "free", now, 1, false)

	s.step(ctx)
	if !s.IsRunning(a.ID) {
		t.Fatal("a is not running")
	}
	if got := queuedReason(t, s, b.ID); got != "group api: 1 of 1 slots in use" {
		t.Errorf("b waits because %q", got)
	}
	if r := lastRun(t, st, b.ID); r.Status != store.StatusQueued || r.QueuedAt == nil {
		t.Errorf("run of b = %+v, want queued", r)
	}
	if u := s.Usage()["api"]; u != 1 {
		t.Errorf("api in use = %d, want 1", u)
	}
	// A job without groups does not wait.
	wait(t, "free ran", func() bool { return lastRun(t, st, free.ID).Status == store.StatusSuccess })

	// b is due again while it waits: it is not queued twice.
	again := now.Add(-time.Second)
	if err := st.SetNextRun(ctx, b.ID, &again); err != nil {
		t.Fatal(err)
	}
	s.step(ctx)
	rs := runs(t, st, b.ID)
	if len(rs) != 2 || rs[0].Status != store.StatusSkipped || rs[0].Error != "previous run is still queued" || rs[1].Status != store.StatusQueued {
		t.Errorf("runs of b = %+v, want the queued one and a skipped one", rs)
	}

	// When a ends, b takes its slot.
	a.release()
	waitIdle(t, s, a.ID)
	s.step(ctx)
	wait(t, "b ran", func() bool {
		return rs[1].ID == lastRunOf(t, st, b.ID, rs[1].ID).ID && lastRunOf(t, st, b.ID, rs[1].ID).Status == store.StatusSuccess
	})
	if _, ok := s.Queued(b.ID); ok {
		t.Error("b is still queued")
	}
}

// lastRunOf returns a run of a job by ID.
func lastRunOf(t *testing.T, st *store.Store, jobID, runID int64) *store.Run {
	t.Helper()
	r, err := st.GetRun(context.Background(), runID)
	if err != nil || r.JobID != jobID {
		t.Fatalf("run %d of job %d: %v", runID, jobID, err)
	}
	return r
}

func TestQueueNoOvertaking(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	ctx := context.Background()
	defineGroups(t, st, map[string]int{"api": 2, "other": 1})
	a := queueJob(t, st, "a", now, 1, true, "api")
	s.step(ctx) // a takes 1 of 2 slots
	heavy := queueJob(t, st, "b-heavy", now, 2, false, "api")
	light := queueJob(t, st, "c-light", now, 1, true, "api", "other")
	elsewhere := queueJob(t, st, "d-elsewhere", now, 1, false, "other")
	s.step(ctx)

	if got := queuedReason(t, s, heavy.ID); got != "group api: 1 of 2 slots in use" {
		t.Errorf("heavy waits because %q", got)
	}
	// The light one would fit in the free slot, but does not pass the heavy one.
	if got := queuedReason(t, s, light.ID); got != "an earlier run waits for group api" {
		t.Errorf("light waits because %q", got)
	}
	// A run in another group goes on: the light one waits in api only.
	wait(t, "elsewhere ran", func() bool { return lastRun(t, st, elsewhere.ID).Status == store.StatusSuccess })

	a.release()
	waitIdle(t, s, a.ID)
	s.step(ctx)
	wait(t, "heavy ran", func() bool { return lastRun(t, st, heavy.ID).Status == store.StatusSuccess })
	waitIdle(t, s, heavy.ID)
	s.step(ctx)
	wait(t, "light started", func() bool { return s.IsRunning(light.ID) })
	light.release()
	waitIdle(t, s, light.ID)
}

func TestQueueJobsThatCannotRun(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	ctx := context.Background()
	defineGroups(t, st, map[string]int{"api": 2})
	undefined := queueJob(t, st, "a-undefined", now, 1, false, "nope")
	tooHeavy := queueJob(t, st, "b-heavy", now, 3, false, "api")
	after := queueJob(t, st, "c-after", now, 1, false, "api")
	s.step(ctx)

	if got := queuedReason(t, s, undefined.ID); got != "group nope is not defined" {
		t.Errorf("undefined waits because %q", got)
	}
	if got := queuedReason(t, s, tooHeavy.ID); got != "the job takes 3 slots, but group api has 2" {
		t.Errorf("heavy waits because %q", got)
	}
	// A run that can never take its slots does not hold up the others.
	wait(t, "after ran", func() bool { return lastRun(t, st, after.ID).Status == store.StatusSuccess })

	// Once the group is defined, the run goes.
	defineGroups(t, st, map[string]int{"api": 2, "nope": 1})
	s.step(ctx)
	wait(t, "undefined ran", func() bool { return lastRun(t, st, undefined.ID).Status == store.StatusSuccess })
}

func TestQueuePauseCancelRemove(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	ctx := context.Background()
	defineGroups(t, st, map[string]int{"api": 1})
	a := queueJob(t, st, "a", now, 1, true, "api")
	paused := queueJob(t, st, "b-paused", now, 1, false, "api")
	canceled := queueJob(t, st, "c-canceled", now, 1, false, "api")
	removed := queueJob(t, st, "d-removed", now, 1, false, "api")
	s.step(ctx)

	// Pausing drops the scheduled run; a run started by hand stays.
	if err := st.SetJobState(ctx, paused.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	s.Paused(ctx, paused.ID)
	if r := lastRun(t, st, paused.ID); r.Status != store.StatusSkipped || r.Error != reasonPaused {
		t.Errorf("run of the paused job = %+v", r)
	}
	manual, err := s.RunNow(ctx, paused.Job, false)
	if err != nil || manual.Status != store.StatusQueued {
		t.Fatalf("manual run of the paused job = %+v, %v", manual, err)
	}
	if _, err := s.RunNow(ctx, paused.Job, false); err != ErrAlreadyQueued {
		t.Errorf("second manual run: err = %v, want ErrAlreadyQueued", err)
	}
	s.Paused(ctx, paused.ID)
	if r := lastRun(t, st, paused.ID); r.Status != store.StatusQueued {
		t.Errorf("manual run after pause = %s, want queued", r.Status)
	}

	if !s.Cancel(ctx, canceled.ID) {
		t.Error("cancel of a queued run: false")
	}
	if r := lastRun(t, st, canceled.ID); r.Status != store.StatusStopped || r.Error != reasonCanceled {
		t.Errorf("canceled run = %+v", r)
	}
	if s.Cancel(ctx, canceled.ID) {
		t.Error("cancel with nothing to cancel: true")
	}

	if err := st.UnindexJob(ctx, removed.ID); err != nil {
		t.Fatal(err)
	}
	s.step(ctx)
	if r := lastRun(t, st, removed.ID); r.Status != store.StatusSkipped || r.Error != reasonFileRemoved {
		t.Errorf("run of the removed job = %+v", r)
	}

	// force starts at once, over the limit.
	forced := queueJob(t, st, "e-forced", now.Add(time.Hour), 1, false, "api")
	if r, err := s.RunNow(ctx, forced.Job, true); err != nil || r.Status == store.StatusQueued {
		t.Errorf("forced run = %+v, %v", r, err)
	}
	if u := s.Usage()["api"]; u != 2 {
		t.Errorf("api in use = %d, want 2 (a and the forced run)", u)
	}
	a.release()
	waitIdle(t, s, forced.ID)
	waitIdle(t, s, a.ID)
}

// A queued run outlives the daemon: the next one starts it.
func TestQueueSurvivesRestart(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	ctx := context.Background()
	defineGroups(t, st, map[string]int{"api": 1})
	a := queueJob(t, st, "a", now, 1, true, "api")
	b := queueJob(t, st, "b", now, 1, false, "api")
	s.step(ctx)
	queued := lastRun(t, st, b.ID)
	a.release()
	s.shutdown()

	s2 := New(st, s.runner, s.log)
	s2.now = s.now
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- s2.Run(runCtx) }()
	wait(t, "b ran after the restart", func() bool { return lastRunOf(t, st, b.ID, queued.ID).Status == store.StatusSuccess })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := len(runs(t, st, b.ID)); n != 1 {
		t.Errorf("runs of b = %d, want 1 (not queued twice)", n)
	}
}

// A once schedule pauses its job when its run is queued; the run still goes.
func TestQueueOnce(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	ctx := context.Background()
	defineGroups(t, st, map[string]int{"api": 1})
	a := queueJob(t, st, "a", now, 1, true, "api")
	at := now.Add(-time.Second).Truncate(time.Minute)
	once := &store.Job{Name: "once", Schedule: schedule.MustParse("once " + at.Format("2006-01-02 15:04")), Kind: store.KindCommand,
		Command: "true", Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, NextRunAt: &at,
		Groups: []string{"api"}, Weight: 1}
	addJob(t, st, once)
	s.step(ctx)
	if !strings.HasPrefix(queuedReason(t, s, once.ID), "group api") {
		t.Fatal("once is not waiting for api")
	}
	a.release()
	waitIdle(t, s, a.ID)
	s.step(ctx)
	wait(t, "once ran", func() bool { return lastRun(t, st, once.ID).Status == store.StatusSuccess })
}

func TestSnapshot(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	ctx := context.Background()
	defineGroups(t, st, map[string]int{"api": 1})
	a := queueJob(t, st, "a", now, 1, true, "api")
	s.step(ctx) // a takes the slot
	b := queueJob(t, st, "b", now, 1, false, "api")
	s.step(ctx) // b is queued first, without a deadline
	c := queueJob(t, st, "c", now, 1, false, "api")
	c.MaxWait = 5 * time.Minute
	if err := st.IndexJob(ctx, c.Job, store.File{Path: "c.yaml"}); err != nil {
		t.Fatal(err)
	}
	s.step(ctx)

	q := s.Snapshot()
	// The run with a deadline comes first, and holds the strict group back.
	if len(q.Order) != 2 || q.Order[0] != c.ID || q.Order[1] != b.ID {
		t.Errorf("order = %v, want c %d then b %d", q.Order, c.ID, b.ID)
	}
	if w := q.Waits[c.ID]; w.Kind != WaitSlots || !w.HoldsBack || w.Deadline.IsZero() {
		t.Errorf("wait of c = %+v", w)
	}
	if w := q.Waits[b.ID]; w.Kind != WaitBehind || w.HoldsBack {
		t.Errorf("wait of b = %+v", w)
	}
	if r, ok := q.Running[a.ID]; !ok || r.Weight != 1 || len(r.Groups) != 1 || r.Groups[0] != "api" || !r.Since.Equal(now) {
		t.Errorf("running = %+v", q.Running)
	}
	if q.Usage["api"] != 1 {
		t.Errorf("usage = %v", q.Usage)
	}
	a.release()
	waitIdle(t, s, a.ID)
}
