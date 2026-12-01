package scheduler

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// retryJob adds a job, due now, that retries up to 3 times with a backoff of
// 10s. Its command writes the attempt to the file attempts in its workdir,
// and fails while the file fail is there.
func retryJob(t *testing.T, st *store.Store, now time.Time, next *time.Time) *store.Job {
	t.Helper()
	j := &store.Job{
		Name: "r", Schedule: schedule.MustParse("0 0 1 1 *"), Kind: store.KindCommand,
		Command: `echo "$ACRON_ATTEMPT $ACRON_RETRY_OF" >> attempts; test ! -f fail`, Workdir: t.TempDir(),
		TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, NextRunAt: next, Weight: 1,
		Retry: &store.Retry{MaxAttempts: 3, Backoff: 10 * time.Second, On: []string{store.StatusFailed}},
	}
	addJob(t, st, j)
	return j
}

func failing(t *testing.T, j *store.Job, fail bool) {
	t.Helper()
	p := filepath.Join(j.Workdir, "fail")
	if fail {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	os.Remove(p)
}

// finishedStatuses records the runs the scheduler tells of.
type finishedStatuses struct {
	sync.Mutex
	got []string
}

func (f *finishedStatuses) add(_ *store.Job, r *store.Run, _ store.FailureState) {
	f.Lock()
	defer f.Unlock()
	f.got = append(f.got, r.Status)
}

func (f *finishedStatuses) list() []string {
	f.Lock()
	defer f.Unlock()
	return slices.Clone(f.got)
}

func newRetryScheduler(t *testing.T) (*Scheduler, *store.Store, *time.Time, *finishedStatuses) {
	t.Helper()
	skipOnWindows(t)
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	told := &finishedStatuses{}
	s := New(st, &Runner{LogDir: filepath.Join(dir, "logs"), Log: log}, log, WithFinished(told.add))
	now := time.Now().Round(0)
	s.now = func() time.Time { return now }
	t.Cleanup(s.shutdown)
	return s, st, &now, told
}

func attempts(t *testing.T, j *store.Job) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(j.Workdir, "attempts"))
	return strings.TrimSpace(string(b))
}

// runKey marks the context of the records of the log about a run.
type runKey struct{}

// runLog keeps the messages of the records of the log, with the run of
// their context.
type runLog struct {
	mu  sync.Mutex
	got []string
}

func (l *runLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *runLog) Handle(ctx context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	id, _ := ctx.Value(runKey{}).(int64)
	l.got = append(l.got, fmt.Sprintf("%s %d", r.Message, id))
	return nil
}
func (l *runLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *runLog) WithGroup(string) slog.Handler      { return l }

func TestRetryUntilSuccess(t *testing.T) {
	s, st, now, told := newRetryScheduler(t)
	ctx := context.Background()
	// Each attempt is told of as it ends (WithEnded), and the log about it
	// has its context (WithRunContext).
	var ended finishedStatuses
	s.ended = func(j *store.Job, r *store.Run) { ended.add(j, r, store.FailureState{}) }
	// Each attempt tells that it started its process (WithStarted), with its
	// attempt.
	var started finishedStatuses
	s.started = func(j *store.Job, r *store.Run) {
		started.add(j, &store.Run{Status: fmt.Sprintf("%d", r.Attempt)}, store.FailureState{})
	}
	s.runContext = func(ctx context.Context, id int64) context.Context { return context.WithValue(ctx, runKey{}, id) }
	logs := &runLog{}
	s.log = slog.New(logs)
	due := now.Add(-time.Second)
	j := retryJob(t, st, *now, &due)
	failing(t, j, true)

	s.step(ctx)
	wait(t, "the first failure", func() bool { return len(runs(t, st, j.ID)) == 2 }) // failed, and its retry queued
	waitIdle(t, s, j.ID)
	rs := runs(t, st, j.ID)
	first, again := rs[1], rs[0]
	if first.Status != store.StatusFailed || again.Status != store.StatusQueued || again.Trigger != store.TriggerRetry ||
		again.Attempt != 2 || again.RetryOf != first.ID || again.NotBefore == nil {
		t.Fatalf("runs: %+v, %+v", first, again)
	}
	if wt := again.NotBefore.Sub(*first.FinishedAt); wt < 10*time.Second || wt > 12*time.Second {
		t.Errorf("waits %s before the retry, want 10s to 11s", wt)
	}
	// Before its time, it waits, whatever the slots.
	s.step(ctx)
	if w, ok := s.Queued(j.ID); !ok || w.Kind != WaitRetry || w.Attempt != 2 || w.Max != 3 {
		t.Errorf("waits with %+v, %v", w, ok)
	}

	*now = now.Add(time.Minute)
	s.step(ctx)
	wait(t, "the second failure", func() bool { return lastRun(t, st, j.ID).Attempt == 3 })
	waitIdle(t, s, j.ID)
	failing(t, j, false)
	*now = now.Add(time.Minute)
	s.step(ctx)
	wait(t, "the success", func() bool { return lastRun(t, st, j.ID).Status == store.StatusSuccess })
	waitIdle(t, s, j.ID)

	if got := attempts(t, j); got != "1 \n2 "+itoa(first.ID)+"\n3 "+itoa(first.ID) {
		t.Errorf("attempts:\n%s", got)
	}
	// Only the last attempt is told of.
	if got := told.list(); !slices.Equal(got, []string{store.StatusSuccess}) {
		t.Errorf("told of %v", got)
	}
	if got := ended.list(); !slices.Equal(got, []string{store.StatusFailed, store.StatusFailed, store.StatusSuccess}) {
		t.Errorf("ended: %v", got)
	}
	if got := started.list(); !slices.Equal(got, []string{"1", "2", "3"}) {
		t.Errorf("started: %v", got)
	}
	logs.mu.Lock()
	defer logs.mu.Unlock()
	for _, want := range []string{"job started " + itoa(first.ID), "retry queued " + itoa(first.ID), "job finished " + itoa(first.ID)} {
		if !slices.Contains(logs.got, want) {
			t.Errorf("no %q in the log: %v", want, logs.got)
		}
	}
}

func TestRetryGivesUp(t *testing.T) {
	s, st, now, told := newRetryScheduler(t)
	ctx := context.Background()
	due := now.Add(-time.Second)
	j := retryJob(t, st, *now, &due)
	failing(t, j, true)
	s.step(ctx)
	for i := 0; i < 3; i++ {
		wait(t, "an attempt", func() bool {
			return len(runs(t, st, j.ID)) >= i+1 && lastRun(t, st, j.ID).Status != store.StatusRunning
		})
		waitIdle(t, s, j.ID)
		*now = now.Add(time.Minute)
		s.step(ctx)
	}
	waitIdle(t, s, j.ID)
	rs := runs(t, st, j.ID)
	if len(rs) != 3 || rs[0].Attempt != 3 || rs[0].Status != store.StatusFailed {
		t.Errorf("runs: %d, last %+v", len(rs), rs[0])
	}
	if got := told.list(); !slices.Equal(got, []string{store.StatusFailed}) {
		t.Errorf("told of %v, want the last failure only", got)
	}
}

// A retry that would come after the next run on schedule is left to it.
func TestRetryLeavesItToTheSchedule(t *testing.T) {
	s, st, now, told := newRetryScheduler(t)
	ctx := context.Background()
	due := now.Add(-time.Second)
	j := retryJob(t, st, *now, &due)
	// The next run is due within a minute, before the retry 5 minutes later.
	j.Schedule = schedule.MustParse("every 1m")
	next := now.Add(time.Minute)
	j.NextRunAt = &next
	j.Retry.Backoff = 5 * time.Minute
	if err := st.IndexJob(ctx, j, store.File{Path: "r.yaml"}); err != nil {
		t.Fatal(err)
	}
	failing(t, j, true)
	if _, err := s.RunNow(ctx, j, false); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobState(ctx, j.ID, true, &next); err != nil {
		t.Fatal(err)
	}
	wait(t, "the failure", func() bool { return lastRun(t, st, j.ID).Status == store.StatusFailed })
	waitIdle(t, s, j.ID)
	if rs := runs(t, st, j.ID); len(rs) != 1 {
		t.Errorf("runs: %d, want no retry", len(rs))
	}
	if got := told.list(); !slices.Equal(got, []string{store.StatusFailed}) {
		t.Errorf("told of %v", got)
	}
}

// A run a stopped daemon did not start runs when it starts again; a run it
// stopped while running is retried when the job retries aborted runs.
func TestRetryOnStart(t *testing.T) {
	s, st, _, _ := newRetryScheduler(t)
	ctx := context.Background()
	j := retryJob(t, st, time.Now(), nil)
	j.Retry.On = []string{store.StatusFailed, store.StatusAborted}
	if err := st.IndexJob(ctx, j, store.File{Path: "r.yaml"}); err != nil {
		t.Fatal(err)
	}
	other := retryJob2(t, st)
	left := &store.Run{JobID: other.ID, Trigger: store.TriggerManual, Status: store.StatusPending, StartedAt: time.Now()}
	stopped := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusRunning, StartedAt: time.Now()}
	for _, r := range []*store.Run{left, stopped} {
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if err := s.Run(runCtx); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetRun(ctx, left.ID); got.Status != store.StatusSuccess {
		t.Errorf("the run left pending: %s, want run on start", got.Status)
	}
	if got, _ := st.GetRun(ctx, stopped.ID); got.Status != store.StatusAborted {
		t.Errorf("the run left running: %s, want aborted", got.Status)
	}
	if r := lastRun(t, st, j.ID); r.Trigger != store.TriggerRetry || r.Status != store.StatusQueued || r.RetryOf != stopped.ID {
		t.Errorf("retry of the aborted run: %+v", r)
	}
}

func retryJob2(t *testing.T, st *store.Store) *store.Job {
	t.Helper()
	j := &store.Job{Name: "other", Schedule: schedule.MustParse("0 0 1 1 *"), Kind: store.KindCommand, Command: "true",
		Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, Weight: 1}
	addJob(t, st, j)
	return j
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
