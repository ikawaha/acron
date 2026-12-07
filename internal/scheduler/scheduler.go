// Package scheduler runs jobs at their scheduled times.
//
// It does not rely on timers firing at the right moment: Go timers may not
// advance while the machine sleeps, so the scheduler wakes up periodically and
// compares the wall clock with each job's next run time instead.
package scheduler

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ikawaha/acron/internal/store"
	"github.com/ikawaha/acron/internal/supervise"
)

const (
	// tick is how often the scheduler checks for due jobs.
	tick = 30 * time.Second
	// grace is how late a run may start and still count as on time.
	// A run later than this was missed (the machine slept or the daemon was down).
	grace = 2 * time.Minute
)

// Errors of RunNow and Cancel.
var (
	// ErrAlreadyRunning is returned by RunNow when the job is running.
	ErrAlreadyRunning = errors.New("job is already running")
	// ErrAlreadyQueued is returned by RunNow when a run of the job waits for its groups.
	ErrAlreadyQueued = errors.New("a run of the job is already queued")
)

// Reasons for which a queued run is dropped.
const (
	reasonPaused      = "the job was paused while the run was queued"
	reasonFileRemoved = "the job file was removed while the run was queued"
	reasonCanceled    = store.ErrorCanceledBeforeStart
)

// Scheduler checks for due jobs and runs them.
//
// A due job is recorded as a queued run, and a run leaves the queue when it
// can take its slots: Weight slots in each of the groups of its job, which
// have MaxConcurrent slots each. A job without groups starts at once. Runs
// leave the queue in the order they entered it; one that waits for a group
// keeps the later runs of that group waiting too (no overtaking), while runs
// of other groups go on.
type Scheduler struct {
	store  *store.Store
	runner Executor
	log    *slog.Logger
	now    func() time.Time

	wake   chan struct{}
	onWake func() // called by Wake too; see WithWake
	// checked tells that checkDue ran once: a later check that finds
	// missed times found them after the machine slept, not after the
	// daemon started.
	checked     bool
	history     int    // runs each job keeps unless it says otherwise; see WithHistory
	historyDays int    // days each job keeps its older runs, without output, unless it says otherwise; see WithHistoryDays
	lang        string // of the texts of the events it records; see WithLang
	// finished is called after a run is recorded, with the failures of its
	// job before it; see WithFinished.
	finished func(j *store.Job, run *store.Run, before store.FailureState)
	ended    func(j *store.Job, run *store.Run) // see WithEnded
	started  func(j *store.Job, run *store.Run) // see WithStarted
	// runContext gives the context of the records of the log about a run;
	// see WithRunContext.
	runContext func(ctx context.Context, runID int64) context.Context
	admitMu    sync.Mutex // one admit at a time

	mu      sync.Mutex                      // guards running and waiting
	running map[int64]*slot                 // job ID -> its current run
	waiting map[int64]Wait                  // job ID -> why its queued run waits; Kind "" until admit has looked at it
	order   []int64                         // job IDs of the queued runs in the order admit last looked at them
	told    map[int64]bool                  // queued runs that cannot start whose event was recorded; guarded by admitMu
	slow    map[int64]bool                  // running runs told of as slow; guarded by admitMu
	act     map[string]*store.GroupActivity // group -> its last start and end
	wakeAt  time.Time                       // when a wait ends (a gap, a deadline); zero for none
	wg      sync.WaitGroup
	// stopRuns, until stopRunsUntil, has the daemon stop the runs under
	// supervisors when it stops (see KeepRuns); guarded by mu.
	stopRuns      bool
	stopRunsUntil time.Time
	// checkedAt is when the scheduler last finished looking at the jobs and
	// the queue, nil for not yet; see CheckedAt.
	checkedAt atomic.Pointer[time.Time]
}

// CheckedAt is when the scheduler last finished looking at the due jobs and
// the queue; zero before it did. It does so at least every tick of the
// clock of the machine while it is awake: time.Since a time long past tells
// that the scheduler is stuck. The time keeps its monotonic reading, which
// does not count the sleep of the machine, as the timer of the loop does not.
func (s *Scheduler) CheckedAt() time.Time {
	if t := s.checkedAt.Load(); t != nil {
		return *t
	}
	return time.Time{}
}

// slot is a running run: the slots it takes, and how to stop it.
type slot struct {
	cancel context.CancelCauseFunc // stops the run, telling why
	groups []string
	weight int
	grace  time.Duration // from SIGTERM to SIGKILL when it is stopped
	since  time.Time     // when it took its slots
	// mono is since with its monotonic reading, which does not advance while
	// the machine sleeps (as the run does not): checkSlow measures with it.
	mono time.Time
	// est is how long the run takes at most, mostly: the p90 of a firm
	// estimate of its job; zero while there is none (see firmP90).
	est time.Duration
	// keeps is set once the process of the run started under a supervisor
	// that goes on without the daemon (Keeper.Keeps).
	keeps bool
}

// end is when the run of the slot is expected to end, not before now;
// false while its job has no firm estimate.
func (sl *slot) end(now time.Time) (time.Time, bool) {
	if sl.est <= 0 {
		return time.Time{}, false
	}
	if e := sl.since.Add(sl.est); e.After(now) {
		return e, true
	}
	return now, true // it runs longer than usual: it may end at any time
}

// Why a run is stopped, as its error tells.
var (
	ErrCanceled       = errors.New("canceled")
	ErrStoppedByPause = errors.New("stopped by a pause of the job")
	errDaemonStopping = errors.New(store.ErrorAbortedWhileRunning)
	// errLeft is why the context of a run ends that the daemon leaves going
	// under its supervisor as it stops: it does no more with it, for the
	// next daemon to take it back (or record it, if it ended meanwhile).
	errLeft = errors.New("left to the next daemon")
)

// Executor runs the runs of jobs: Runner, or a fake one in tests.
// Keeper is an Executor whose runs may go on without the daemon, under
// supervisors, for the next daemon to take back (see Runner).
type Keeper interface {
	Executor
	// Keeps tells whether the process of run, once started, goes on when
	// the daemon stops.
	Keeps(run *store.Run) bool
	// Left tells what became of a run that a daemon before left running,
	// filling it in when its process ended (LeftEnded).
	Left(j *store.Job, run *store.Run) Leftover
	// Await waits for the process of a run left running (LeftRunning) to
	// end, and fills in run; ctx ending stops it.
	Await(ctx context.Context, j *store.Job, run *store.Run)
}

type Executor interface {
	// Run runs a job and records the result in run. It calls started just
	// before the job starts, and returns when the job ended.
	Run(ctx context.Context, j *store.Job, run *store.Run, started func() error)
	// RemoveLogs removes the logs of runs that were deleted.
	RemoveLogs(paths []string)
}

var _ Executor = (*Runner)(nil)

// Option configures a Scheduler.
type Option func(*Scheduler)

// WithHistory sets how many runs each job keeps, unless it says otherwise;
// older runs and their logs are deleted (see store.PruneRuns).
func WithHistory(n int) Option {
	return func(s *Scheduler) {
		if n > 0 {
			s.history = n
		}
	}
}

// WithHistoryDays sets for how many days each job keeps its runs older than
// its history, without their output and input, unless it says otherwise; 0
// keeps none of them (see store.PruneRuns).
func WithHistoryDays(n int) Option {
	return func(s *Scheduler) {
		if n >= 0 {
			s.historyDays = n
		}
	}
}

// WithLang sets the language ("ja" or "en") of the texts of the events the
// scheduler records.
func WithLang(lang string) Option {
	return func(s *Scheduler) { s.lang = lang }
}

// WithFinished makes the scheduler call f after each run it executed is
// recorded, with the failures of the job before the run, such as to tell of
// failures. f runs in the goroutine of the run.
func WithFinished(f func(j *store.Job, run *store.Run, before store.FailureState)) Option {
	return func(s *Scheduler) { s.finished = f }
}

// WithStarted makes the scheduler call f when a run it executes starts its
// process (once for a run of per_item), each attempt of a retry too, such as
// to tell of it. f runs in the goroutine of the run, and must not hold it up.
func WithStarted(f func(j *store.Job, run *store.Run)) Option {
	return func(s *Scheduler) { s.started = f }
}

// WithEnded makes the scheduler call f after each run it executed is
// recorded, the attempts that are retried too (WithFinished is not called
// for those), such as to send its telemetry. f runs in the goroutine of the
// run.
func WithEnded(f func(j *store.Job, run *store.Run)) Option {
	return func(s *Scheduler) { s.ended = f }
}

// WithRunContext makes the scheduler write the records of the log about a
// run it executes with the context f gives, such as one with the trace of
// the run.
func WithRunContext(f func(ctx context.Context, runID int64) context.Context) Option {
	return func(s *Scheduler) { s.runContext = f }
}

// WithWake makes Wake call f as well as waking the loop. Tests use it to see
// the wakes, which the loop of Run would act on, and act on them in its stead.
func WithWake(f func()) Option {
	return func(s *Scheduler) { s.onWake = f }
}

// New creates a scheduler.
func New(st *store.Store, runner Executor, log *slog.Logger, opts ...Option) *Scheduler {
	s := &Scheduler{
		store:       st,
		runner:      runner,
		log:         log,
		now:         func() time.Time { return time.Now().Round(0) }, // wall clock only
		wake:        make(chan struct{}, 1),
		running:     map[int64]*slot{},
		waiting:     map[int64]Wait{},
		told:        map[int64]bool{},
		slow:        map[int64]bool{},
		act:         map[string]*store.GroupActivity{},
		history:     store.DefaultHistory,
		historyDays: store.DefaultHistoryDays,
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Wake asks the scheduler to check for due jobs and the queue now, e.g.
// after a job or a group changed, or a run ended.
func (s *Scheduler) Wake() {
	if s.onWake != nil {
		s.onWake()
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// IsRunning reports whether the job is running now.
func (s *Scheduler) IsRunning(jobID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.running[jobID]
	return ok
}

// Queued reports whether a run of the job waits in the queue, and why.
func (s *Scheduler) Queued(jobID int64) (Wait, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.waiting[jobID]
	return w, ok
}

// Queue is the queue as the scheduler last looked at it, with the runs
// that take slots now; see Snapshot.
type Queue struct {
	// Order is the job IDs of the queued runs in the order admit looks at
	// them: the nearest deadline first, then in the order they were queued.
	// A run queued after the last look is not in it yet.
	Order   []int64
	Waits   map[int64]Wait       // job ID -> why its queued run waits
	Running map[int64]RunningRun // job ID -> its running run
	Usage   map[string]int       // group -> slots in use
	Act     map[string]store.GroupActivity
}

// RunningRun is a run that takes slots now.
type RunningRun struct {
	Groups []string
	Weight int
	Since  time.Time // when it took its slots
}

// Snapshot returns the queue and the running runs at one time.
func (s *Scheduler) Snapshot() Queue {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := Queue{Waits: make(map[int64]Wait, len(s.waiting)), Running: make(map[int64]RunningRun, len(s.running)),
		Usage: s.usage(), Act: make(map[string]store.GroupActivity, len(s.act))}
	for _, id := range s.order {
		if _, ok := s.waiting[id]; ok {
			q.Order = append(q.Order, id)
		}
	}
	for id, w := range s.waiting {
		q.Waits[id] = w
	}
	for id, sl := range s.running {
		q.Running[id] = RunningRun{Groups: slices.Clone(sl.groups), Weight: sl.weight, Since: sl.since}
	}
	for g, a := range s.act {
		q.Act[g] = *a
	}
	return q
}

// Activity returns when a run of each group last started and ended.
func (s *Scheduler) Activity() map[string]store.GroupActivity {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := make(map[string]store.GroupActivity, len(s.act))
	for g, a := range s.act {
		m[g] = *a
	}
	return m
}

// activity returns the activity of a group, to update. It holds s.mu.
func (s *Scheduler) activity(group string) *store.GroupActivity {
	a, ok := s.act[group]
	if !ok {
		a = &store.GroupActivity{}
		s.act[group] = a
	}
	return a
}

// Usage returns the slots in use in each group.
func (s *Scheduler) Usage() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usage()
}

func (s *Scheduler) usage() map[string]int {
	u := map[string]int{}
	for _, r := range s.running {
		for _, g := range r.groups {
			u[g] += r.weight
		}
	}
	return u
}

// Run runs the scheduler until ctx is canceled, then cancels the running jobs and waits for them.
func (s *Scheduler) Run(ctx context.Context) error {
	// Runs left queued by a previous daemon did nothing yet: they stay in
	// the queue. Those that left it did, or may have: they are taken back
	// when they go on under their supervisors, recorded when they ended
	// meanwhile, and aborted otherwise (see takeBack).
	requeued, err := s.store.RequeuePending(ctx)
	if err != nil {
		return fmt.Errorf("queue again the runs not started: %w", err)
	}
	if requeued > 0 {
		s.log.Info("queued again the runs a previous daemon did not start", "count", requeued)
	}
	if err := s.takeBack(ctx); err != nil {
		return fmt.Errorf("take back the runs left running: %w", err)
	}
	if err := s.initNextRuns(ctx); err != nil {
		return err
	}
	// The gaps of the groups count from the runs of the previous daemon.
	act, err := s.store.GroupActivities(ctx)
	if err != nil {
		return fmt.Errorf("read the activity of the groups: %w", err)
	}
	s.mu.Lock()
	for g, a := range act {
		*s.activity(g) = a
	}
	s.mu.Unlock()

	// Know the runs that wait before checking for due jobs, so that a due
	// job whose run waits is not queued twice.
	s.admit(ctx)
	for {
		s.step(ctx)
		// Check again at the next tick, or when a wait ends, if sooner.
		wait := tick
		s.mu.Lock()
		at := s.wakeAt
		s.mu.Unlock()
		if !at.IsZero() {
			wait = min(wait, max(at.Sub(s.now()), 0)+wakeSlack)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			s.shutdown()
			return nil
		case <-t.C:
		case <-s.wake:
			t.Stop()
		}
	}
}

// wakeSlack is added to the end of a wait, so that the check that follows
// finds it over.
const wakeSlack = 100 * time.Millisecond

// Check does once what the scheduler does at each tick: it queues the due
// jobs and starts the queued runs that can start.
func (s *Scheduler) Check(ctx context.Context) { s.step(ctx) }

// step queues the due jobs and starts the queued runs that can.
func (s *Scheduler) step(ctx context.Context) {
	s.checkDue(ctx)
	s.admit(ctx)
	s.checkSlow(ctx)
	now := time.Now() // with its monotonic reading
	s.checkedAt.Store(&now)
}

// checkSlow tells of each running run that takes much longer than the runs
// of its job usually do (store.DurationEstimate.LongAfter, by a firm
// estimate), once, as an event: it may be stuck. The run goes on.
func (s *Scheduler) checkSlow(ctx context.Context) {
	runs, err := s.store.RunningRuns(ctx)
	if err != nil {
		s.log.Error("list running runs", "err", err)
		return
	}
	s.admitMu.Lock()
	defer s.admitMu.Unlock()
	now := s.now()
	running := make(map[int64]bool, len(runs))
	for _, r := range runs {
		running[r.ID] = true
		if s.slow[r.ID] {
			continue
		}
		ds, err := s.store.Durations(ctx, r.JobID, store.DurationRuns)
		if err != nil || len(ds) == 0 {
			continue
		}
		e := store.EstimateDurations(ds)
		// The time it ran, without the sleep of the machine when its slot
		// tells; by the wall clock otherwise.
		took := now.Sub(r.StartedAt)
		s.mu.Lock()
		if sl, ok := s.running[r.JobID]; ok && !sl.mono.IsZero() {
			took = time.Since(sl.mono)
		}
		s.mu.Unlock()
		if e.Tentative() || took <= e.LongAfter() {
			continue
		}
		s.slow[r.ID] = true
		j, err := s.store.GetJob(ctx, r.JobID)
		if err != nil || j.Quiet {
			continue
		}
		if done, err := s.store.HasRunEvent(ctx, r.ID, store.EventSlow); err != nil || done {
			continue // told of before the daemon restarted
		}
		ev := &store.Event{Kind: store.EventSlow, JobID: j.ID, JobName: j.Name, RunID: r.ID,
			Status: store.StatusRunning, Error: slowText(took, e, s.lang)}
		if err := s.store.AddEvent(ctx, ev); err != nil {
			s.log.Error("record event", "job", j.Name, "err", err)
		}
	}
	for id := range s.slow {
		if !running[id] {
			delete(s.slow, id)
		}
	}
}

// slowText tells that a run has taken took, much longer than e, in lang.
func slowText(took time.Duration, e store.DurationEstimate, lang string) string {
	if lang == "ja" {
		return fmt.Sprintf("%s たっても終わりません（ふだん %s、10 回に 9 回は %s 以内）", shortDuration(took), shortDuration(e.Median), shortDuration(e.P90))
	}
	return fmt.Sprintf("still running after %s (usually %s, 9 runs in 10 within %s)", shortDuration(took), shortDuration(e.Median), shortDuration(e.P90))
}

// shortDuration is a duration in a few characters, such as 45s, 2m30s or
// 1h5m.
func shortDuration(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour && d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

// initNextRuns sets the next run of enabled jobs that have none (e.g. jobs whose schedule was fixed by hand).
func (s *Scheduler) initNextRuns(ctx context.Context) error {
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	for _, j := range jobs {
		if !j.Enabled || j.NextRunAt != nil || j.Schedule.IsWithin() { // checkDue plans a within job
			continue
		}
		next, err := j.Next(now)
		if err != nil {
			s.log.Error("invalid schedule", "job", j.Name, "err", err)
			continue
		}
		if next == nil {
			continue // a once schedule whose time has passed
		}
		if err := s.store.SetNextRun(ctx, j.ID, next); err != nil {
			return err
		}
	}
	return nil
}

func (s *Scheduler) checkDue(ctx context.Context) {
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		s.log.Error("list jobs", "err", err)
		return
	}
	now := s.now()
	var missed store.Missed
	for _, j := range jobs {
		if !j.Enabled {
			continue
		}
		// A within job whose runs or schedule changed has no next run: its
		// runs tell it. One that runs or waits gets it when the run ends.
		if j.Schedule.IsWithin() && j.NextRunAt == nil && !s.busy(j.ID) {
			s.planNext(ctx, j)
		}
		if j.NextRunAt == nil || j.NextRunAt.After(now) {
			continue
		}
		due := *j.NextRunAt
		switch s.dispatch(ctx, j, now) {
		case caughtUp:
			missed.Ran++
		case missedSkipped:
			missed.Skipped++
		default:
			continue
		}
		if missed.Jobs++; missed.Since.IsZero() || due.Before(missed.Since) {
			missed.Since = due
		}
	}
	afterStart := !s.checked
	s.checked = true
	if missed.Jobs > 0 {
		missed.AfterStart = afterStart
		e := &store.Event{Kind: store.EventMissed, Missed: &missed, At: time.Unix(now.Unix(), 0)}
		if err := s.store.AddEvent(ctx, e); err != nil {
			s.log.Error("record missed runs", "err", err)
		}
		s.log.Info("jobs missed times of their schedules", "jobs", missed.Jobs, "ran", missed.Ran, "skipped", missed.Skipped, "since", missed.Since, "after_start", afterStart)
	}
}

// What dispatch did with a due job, for the missed runs a check tells of.
type dispatched int

const (
	onTime        dispatched = iota // on time, or not a run of the schedule
	caughtUp                        // late (missed), queued once (catch_up: once)
	missedSkipped                   // late (missed), not run
)

// maxMissed is how many missed times of a schedule a late run counts at most.
const maxMissed = 1000

// countMissed counts the times of the schedule of j from due, the first one
// missed, until now (at most maxMissed).
func countMissed(j *store.Job, due, now time.Time) int {
	n, t := 1, due
	for n < maxMissed {
		next, err := j.Next(t)
		if err != nil || next == nil || next.After(now) {
			break
		}
		n, t = n+1, *next
	}
	return n
}

// busy reports whether a job runs, or a run of it waits in the queue.
func (s *Scheduler) busy(jobID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, running := s.running[jobID]
	_, waiting := s.waiting[jobID]
	return running || waiting
}

// dispatch handles a due job: it queues a run, or records why it was
// skipped, and advances its next run. It tells whether the run was late,
// missed while the machine slept or the daemon was stopped.
func (s *Scheduler) dispatch(ctx context.Context, j *store.Job, now time.Time) dispatched {
	if j.Schedule.IsWithin() {
		s.dispatchWithin(ctx, j, now)
		return onTime
	}
	next, err := j.Next(now)
	if err != nil {
		s.log.Error("invalid schedule; pausing job", "job", j.Name, "err", err)
		j.Enabled = false
		j.NextRunAt = nil
		if err := s.store.SetJobState(ctx, j.ID, false, nil); err != nil {
			s.log.Error("pause job", "job", j.Name, "err", err)
		}
		return onTime
	}
	// The next run time moves forward in the same transaction that records
	// this run (or its skip). If recording fails, the time stays due and the
	// next check tries again. A schedule with no more runs (once) is paused
	// in the same way, and the job stays with its runs.
	adv := &advance{next}
	run := &store.Run{Trigger: store.TriggerSchedule}
	if late := now.Sub(*j.NextRunAt); late > grace {
		due := *j.NextRunAt
		run = &store.Run{Trigger: store.TriggerCatchUp, Missed: countMissed(j, due, now), MissedSince: &due}
		if j.CatchUp == store.CatchUpSkip {
			s.recordSkippedRun(ctx, j, run, adv,
				fmt.Sprintf("missed the run due at %s (catch_up=skip)", due.Format(time.RFC3339)))
			return missedSkipped
		}
	}
	missed := onTime
	if run.Missed > 0 {
		missed = caughtUp
	}
	switch err := s.reserve(j.ID); {
	case errors.Is(err, ErrAlreadyRunning):
		s.recordSkippedRun(ctx, j, run, adv, "previous run is still running")
	case errors.Is(err, ErrAlreadyQueued):
		s.recordSkippedRun(ctx, j, run, adv, "previous run is still queued")
	default:
		if _, err := s.enqueueRun(ctx, j, run, adv); err != nil {
			s.log.Error("queue job", "job", j.Name, "err", err)
			return onTime
		}
		return missed
	}
	if missed == caughtUp {
		return missedSkipped
	}
	return onTime
}

// dispatchWithin queues a run of a due within job. A job that runs or waits
// is left as it is, not skipped: the end of its run plans the next. The next
// run moves a Within ahead, in case nothing plans it sooner (the queued run
// is canceled).
func (s *Scheduler) dispatchWithin(ctx context.Context, j *store.Job, now time.Time) {
	p, err := j.Schedule.WithinParams()
	if err != nil {
		s.log.Error("invalid schedule", "job", j.Name, "err", err)
		return
	}
	if s.reserve(j.ID) != nil {
		return
	}
	next := time.Unix(now.Add(p.Within).Unix(), 0)
	if _, err := s.enqueue(ctx, j, store.TriggerSchedule, &advance{&next}); err != nil {
		s.log.Error("queue job", "job", j.Name, "err", err)
	}
}

// reserve marks a job as having a queued run before the run is recorded,
// under the same lock as the check that it has none, so that no one else
// queues it meanwhile. enqueue then records the run.
func (s *Scheduler) reserve(jobID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.running[jobID]; ok {
		return ErrAlreadyRunning
	}
	if _, ok := s.waiting[jobID]; ok {
		return ErrAlreadyQueued
	}
	s.waiting[jobID] = Wait{}
	return nil
}

// enqueue records a queued run of a job that reserve marked. A scheduled run
// passes adv, a manual run nil. If the run cannot be recorded, the mark goes.
func (s *Scheduler) enqueue(ctx context.Context, j *store.Job, trigger string, adv *advance) (*store.Run, error) {
	return s.enqueueRun(ctx, j, &store.Run{Trigger: trigger}, adv)
}

// enqueueRun records run, of which the trigger and what it repeats are
// given, as queued.
func (s *Scheduler) enqueueRun(ctx context.Context, j *store.Job, run *store.Run, adv *advance) (*store.Run, error) {
	now := time.Unix(s.now().Unix(), 0)
	run.JobID, run.Status, run.StartedAt, run.QueuedAt = j.ID, store.StatusQueued, now, &now
	if err := s.createRun(ctx, run, adv); err != nil {
		s.mu.Lock()
		delete(s.waiting, j.ID)
		s.mu.Unlock()
		return nil, err
	}
	return run, nil
}

// RunNow runs a job now, whether or not it is paused. The run waits for the
// slots of its groups like a scheduled one; with force, it starts at once,
// and takes its slots even if they are not free.
func (s *Scheduler) RunNow(ctx context.Context, j *store.Job, force bool) (*store.Run, error) {
	return s.runNow(ctx, j, &store.Run{Trigger: store.TriggerManual}, force)
}

// ErrNoInput is returned by RerunNow for a run whose input was not saved.
var ErrNoInput = errors.New("the run has no saved input: it ran before acron saved the inputs of runs, did not start, or is older than the history of the job and kept without its input")

// RerunNow runs a past run of a job again, with the input it had, as RunNow
// runs the job: it waits for the slots of its groups unless force.
func (s *Scheduler) RerunNow(ctx context.Context, j *store.Job, past *store.Run, force bool) (*store.Run, error) {
	if past.Input == nil {
		return nil, ErrNoInput
	}
	in := past.Input
	if len(past.FailedItems) > 0 {
		in = in.WithItems(past.FailedItems) // a run of a process for each item: the items that failed
	}
	return s.runNow(ctx, j, &store.Run{Trigger: store.TriggerRerun, RerunOf: past.ID, Input: in}, force)
}

// runNow queues run, or starts it at once with force, and admits the queue.
func (s *Scheduler) runNow(ctx context.Context, j *store.Job, run *store.Run, force bool) (*store.Run, error) {
	if force {
		return s.startRun(ctx, j, run)
	}
	if err := s.reserve(j.ID); err != nil {
		return nil, err
	}
	run, err := s.enqueueRun(ctx, j, run, nil)
	if err != nil {
		return nil, err
	}
	s.admit(ctx)
	if got, err := s.store.GetRun(ctx, run.ID); err == nil {
		run = got
	}
	return run, nil
}

// admission is a queued run that leaves the queue.
type admission struct {
	job    *store.Job
	run    *store.Run
	runCtx context.Context
}

// deadline is when a queued run is dropped for waiting longer than the
// max_wait of its job; zero for none.
func deadline(j *store.Job, r *store.Run) time.Time {
	if j == nil || j.MaxWait <= 0 || r.QueuedAt == nil {
		return time.Time{}
	}
	return r.QueuedAt.Add(j.MaxWait)
}

// deadlines tells when the queued runs are due, by job ID: the max_wait of a
// job, or the deadline of a within job, which is not dropped past it.
func (s *Scheduler) deadlines(ctx context.Context, runs []*store.Run, byID map[int64]*store.Job) map[int64]time.Time {
	due := make(map[int64]time.Time, len(runs))
	for _, r := range runs {
		j, ok := byID[r.JobID]
		if !ok {
			continue
		}
		if !j.Schedule.IsWithin() {
			due[j.ID] = deadline(j, r)
			continue
		}
		plan, err := PlanWithin(ctx, s.store, j)
		if err != nil {
			s.log.Error("plan the next run", "job", j.Name, "err", err)
			continue
		}
		due[j.ID] = plan.Deadline
	}
	return due
}

// admit starts the queued runs that can take their slots now, the ones with
// the nearest deadline first (then in the order they were queued), and drops
// those of jobs that were removed or that waited longer than their max_wait.
func (s *Scheduler) admit(ctx context.Context) {
	s.admitMu.Lock()
	defer s.admitMu.Unlock()
	runs, err := s.store.QueuedRuns(ctx)
	if err != nil {
		s.log.Error("list queued runs", "err", err)
		return
	}
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		s.log.Error("list jobs", "err", err)
		return
	}
	byID := make(map[int64]*store.Job, len(jobs))
	for _, j := range jobs {
		byID[j.ID] = j
	}
	list, err := s.store.ListGroups(ctx)
	if err != nil {
		s.log.Error("list groups", "err", err)
		return
	}
	groups := make(map[string]*store.Group, len(list))
	for _, g := range list {
		groups[g.Name] = g
	}
	dues := s.deadlines(ctx, runs, byID)
	ests := make(map[int64]time.Duration, len(runs))
	for _, r := range runs {
		if _, ok := byID[r.JobID]; ok {
			ests[r.JobID] = s.firmP90(ctx, r.JobID)
		}
	}
	// Earliest deadline first; runs without one keep the order of the queue.
	slices.SortStableFunc(runs, func(a, b *store.Run) int {
		da, db := dues[a.JobID], dues[b.JobID]
		switch {
		case da.IsZero() && db.IsZero():
			return 0
		case da.IsZero():
			return 1
		case db.IsZero():
			return -1
		}
		return da.Compare(db)
	})

	type drop struct {
		run    *store.Run
		reason string
	}
	type blockedRun struct {
		job  *store.Job
		run  *store.Run
		wait Wait
	}
	var (
		drops     []drop
		starts    []admission
		cannotRun []blockedRun
		wakeAt    time.Time
	)
	soonest := func(t time.Time) {
		if !t.IsZero() && (wakeAt.IsZero() || t.Before(wakeAt)) {
			wakeAt = t
		}
	}
	now := s.now()
	s.mu.Lock()
	usage := s.usage()
	blocked := map[string]bool{} // groups in which an earlier run keeps the later ones waiting
	// In a backfill group, the first run with a deadline that waits for its
	// slots keeps them for when it is expected to have them (lookahead).
	reserved := map[string]*reservation{}
	// The marks are updated for the runs read here only: a job reserved
	// after they were read keeps its mark, as its run is not recorded yet.
	waiting := s.waiting
	order := make([]int64, 0, len(runs))
	for _, r := range runs {
		j, ok := byID[r.JobID]
		if !ok {
			drops = append(drops, drop{r, reasonFileRemoved})
			delete(waiting, r.JobID)
			continue
		}
		due := dues[j.ID]
		within := j.Schedule.IsWithin()
		if !within && !due.IsZero() && !now.Before(due) {
			drops = append(drops, drop{r, fmt.Sprintf("waited longer than max_wait (%s)", j.MaxWait)})
			delete(waiting, j.ID)
			continue
		}
		// A run again of a failed run waits for its time, whatever the slots.
		if r.NotBefore != nil && now.Before(*r.NotBefore) {
			w := Wait{Kind: WaitRetry, Attempt: r.Attempt, Until: *r.NotBefore, Deadline: due}
			if j.Retry != nil {
				w.Max = j.Retry.MaxAttempts
			}
			waiting[j.ID] = w
			order = append(order, j.ID)
			soonest(*r.NotBefore)
			continue
		}
		// A within job is not dropped at its deadline: there is no need to
		// wake for it.
		dropAt := due
		if within {
			dropAt = time.Time{}
		}
		if _, busy := s.running[j.ID]; busy {
			waiting[j.ID] = Wait{Kind: WaitRunning, Deadline: due} // started by hand with force
			order = append(order, j.ID)
			soonest(dropAt)
			continue
		}
		// No run starts in a blackout window of the job or of its groups.
		// It does not keep the others waiting: they have windows of their own.
		if bs, err := j.Blackouts(groups); err != nil {
			s.log.Error("read the blackout", "job", j.Name, "err", err)
		} else if bs.In(now) {
			end := bs.End(now)
			waiting[j.ID] = Wait{Kind: WaitBlackout, Until: end, Deadline: due}
			order = append(order, j.ID)
			soonest(end)
			soonest(dropAt)
			continue
		}
		if w, stuck := s.fits(j, groups, usage, blocked, now); w.Kind != "" {
			w.Deadline = due
			soonest(w.Until)
			soonest(dropAt)
			// An overdue within run is no longer overtaken.
			overdue := within && !due.IsZero() && !now.Before(due)
			for _, g := range stuck {
				if blocked[g] {
					continue // an earlier run holds the group back
				}
				if overdue || starving(j, r, groups[g], now) || groups[g].Queue != store.QueueBackfill {
					blocked[g] = true
					w.HoldsBack = true
				}
			}
			if !due.IsZero() {
				for _, g := range stuck {
					if blocked[g] || reserved[g] != nil || groups[g].Queue != store.QueueBackfill {
						continue
					}
					if at, extra, ok := s.shadow(g, groups[g], j.Weight, usage, now); ok {
						reserved[g] = &reservation{job: j.Name, deadline: due, at: at, extra: extra}
					}
				}
			}
			waiting[j.ID] = w
			order = append(order, j.ID)
			if w.Blocked() {
				cannotRun = append(cannotRun, blockedRun{j, r, w})
			}
			continue
		}
		if w, ok := lookahead(j, r, ests[j.ID], groups, reserved, now); !ok {
			w.Deadline = due
			soonest(dropAt)
			waiting[j.ID] = w
			order = append(order, j.ID)
			continue
		}
		for _, g := range j.Groups {
			usage[g] += j.Weight
			s.activity(g).LastStart = now
		}
		runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
		s.running[j.ID] = &slot{cancel: cancel, groups: j.Groups, weight: j.Weight, grace: j.Grace(), since: now, mono: time.Now(), est: ests[j.ID]}
		delete(waiting, j.ID)
		starts = append(starts, admission{j, r, runCtx})
	}
	s.order = order
	earlier := !wakeAt.IsZero() && (s.wakeAt.IsZero() || wakeAt.Before(s.wakeAt))
	s.wakeAt = wakeAt
	s.mu.Unlock()
	if earlier {
		s.Wake() // so that the loop waits for the new, sooner end of a wait
	}

	// A run that cannot start is told of once, as an event; it waits until
	// its job or group is changed.
	queuedIDs := make(map[int64]bool, len(runs))
	for _, r := range runs {
		queuedIDs[r.ID] = true
	}
	for id := range s.told {
		if !queuedIDs[id] {
			delete(s.told, id)
		}
	}
	for _, b := range cannotRun {
		if s.told[b.run.ID] {
			continue
		}
		s.told[b.run.ID] = true
		if b.job.Quiet {
			continue
		}
		if done, err := s.store.HasRunEvent(ctx, b.run.ID, store.EventBlocked); err != nil || done {
			continue // told of before the daemon restarted
		}
		e := &store.Event{Kind: store.EventBlocked, JobID: b.job.ID, JobName: b.job.Name, RunID: b.run.ID,
			Status: store.StatusQueued, Error: b.wait.Text(s.lang)}
		if err := s.store.AddEvent(ctx, e); err != nil {
			s.log.Error("record event", "job", b.job.Name, "err", err)
		}
	}
	for _, d := range drops {
		if err := s.store.DropQueuedRun(ctx, d.run.ID, store.StatusSkipped, d.reason); err != nil && !errors.Is(err, store.ErrNotQueued) {
			s.log.Error("drop queued run", "run", d.run.ID, "err", err)
			continue
		}
		s.log.Info("queued run dropped", "run", d.run.ID, "reason", d.reason)
	}
	for _, a := range starts {
		// A run gets the input of the job now, unless it repeats a run.
		if a.run.Input == nil {
			a.run.Input = store.InputOf(a.job)
		}
		if err := s.store.StartQueuedRun(ctx, a.run, s.now()); err != nil {
			if !errors.Is(err, store.ErrNotQueued) {
				s.log.Error("start queued run", "job", a.job.Name, "run", a.run.ID, "err", err)
			}
			s.release(a.job.ID)
			continue
		}
		s.execute(a.job, a.run, a.runCtx)
	}
}

// starving reports whether a run waited so long that, in a backfill group,
// it is no longer overtaken: StarveAfter of the group, or half its max_wait.
func starving(j *store.Job, r *store.Run, g *store.Group, now time.Time) bool {
	if g == nil || r.QueuedAt == nil {
		return false
	}
	waited := now.Sub(*r.QueuedAt)
	return waited >= g.StarveAfter || (j.MaxWait > 0 && waited >= j.MaxWait/2)
}

// reservation is the slots of a backfill group that the first run with a
// deadline waiting for them keeps: it is expected to have them at at, when
// extra slots are left over besides its own.
type reservation struct {
	job      string    // the job of the run
	deadline time.Time // of the run
	at       time.Time
	extra    int
}

// firmP90 is how long the runs of a job take at most, mostly: the p90 of
// its latest successful runs, once they are enough for a firm estimate
// (store.DurationEstimate.Tentative); zero before.
func (s *Scheduler) firmP90(ctx context.Context, jobID int64) time.Duration {
	ds, err := s.store.Durations(ctx, jobID, store.DurationRuns)
	if err != nil {
		s.log.Error("read the durations", "job", jobID, "err", err)
		return 0
	}
	if len(ds) < store.FirmDurationRuns {
		return 0
	}
	if e := store.EstimateDurations(ds); !e.Tentative() {
		return e.P90
	}
	return 0
}

// shadow tells when a run of weight is expected to have its slots in group
// name, by the expected ends of the runs that take them, and how many
// slots are left over then; false when a run in the group has no firm
// estimate, which tells nothing of when it ends. It holds s.mu.
func (s *Scheduler) shadow(name string, g *store.Group, weight int, usage map[string]int, now time.Time) (time.Time, int, bool) {
	type end struct {
		at     time.Time
		weight int
	}
	var ends []end
	for _, sl := range s.running {
		if !slices.Contains(sl.groups, name) {
			continue
		}
		at, ok := sl.end(now)
		if !ok {
			return time.Time{}, 0, false
		}
		ends = append(ends, end{at, sl.weight})
	}
	slices.SortFunc(ends, func(a, b end) int { return a.at.Compare(b.at) })
	free, at := g.MaxConcurrent-usage[name], now
	for _, e := range ends {
		if free >= weight {
			break
		}
		free, at = free+e.weight, e.at
	}
	if free < weight {
		return time.Time{}, 0, false
	}
	return at, free - weight, true
}

// lookahead tells whether a run that can take its slots now may take them
// past the reservations of its groups: when it is expected to end before
// the reserved run has them (by est, the p90 of a firm estimate), or when
// it fits in the slots left over then. A run without a firm estimate, and
// one that waited so long that it is no longer overtaken (starving), take
// them as before. It takes the left-over slots it uses.
func lookahead(j *store.Job, r *store.Run, est time.Duration, groups map[string]*store.Group, reserved map[string]*reservation, now time.Time) (Wait, bool) {
	var take []*reservation
	for _, g := range j.Groups {
		res := reserved[g]
		if res == nil || est <= 0 || !now.Add(est).After(res.at) || starving(j, r, groups[g], now) {
			continue
		}
		if j.Weight <= res.extra {
			take = append(take, res)
			continue
		}
		return Wait{Kind: WaitLookahead, Group: g, AheadOf: res.job, AheadDeadline: res.deadline}, false
	}
	for _, res := range take {
		res.extra -= j.Weight
	}
	return Wait{}, true
}

// fits tells why a job cannot take its slots now, and the groups in which
// it waits for them; a Wait of no Kind means it can. It holds s.mu.
func (s *Scheduler) fits(j *store.Job, groups map[string]*store.Group, usage map[string]int, blocked map[string]bool, now time.Time) (Wait, []string) {
	var (
		w     Wait
		stuck []string
	)
	why := func(v Wait) {
		if w.Kind == "" {
			w = v
		}
	}
	for _, name := range j.Groups {
		g, ok := groups[name]
		if !ok {
			why(Wait{Kind: WaitUndefined, Group: name})
			continue
		}
		if j.Weight > g.MaxConcurrent {
			// It never fits: it does not hold up the others.
			why(Wait{Kind: WaitTooHeavy, Group: name, Weight: j.Weight, Max: g.MaxConcurrent})
			continue
		}
		a := s.act[name]
		switch {
		case blocked[name]:
			why(Wait{Kind: WaitBehind, Group: name})
		case usage[name]+j.Weight > g.MaxConcurrent:
			why(Wait{Kind: WaitSlots, Group: name, Used: usage[name], Max: g.MaxConcurrent})
		case a != nil && g.MinGap > 0 && now.Before(a.LastStart.Add(g.MinGap)):
			why(Wait{Kind: WaitMinGap, Group: name, Until: a.LastStart.Add(g.MinGap)})
		case a != nil && g.Cooldown > 0 && !a.LastEnd.IsZero() && now.Before(a.LastEnd.Add(g.Cooldown)):
			why(Wait{Kind: WaitCooldown, Group: name, Until: a.LastEnd.Add(g.Cooldown)})
		default:
			continue
		}
		stuck = append(stuck, name)
	}
	return w, stuck
}

// advance is the move of a job to its next run time, saved together with a
// scheduled run. A nil next means the schedule has no more runs.
type advance struct{ next *time.Time }

// startRun records run, a manual run or a rerun, and starts it at once,
// whatever the slots of its groups.
func (s *Scheduler) startRun(ctx context.Context, j *store.Job, run *store.Run) (*store.Run, error) {
	est := s.firmP90(ctx, j.ID)
	s.mu.Lock()
	if _, ok := s.running[j.ID]; ok {
		s.mu.Unlock()
		return nil, ErrAlreadyRunning
	}
	// Runs outlive the request that started them; they stop only on timeout or shutdown.
	runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	s.running[j.ID] = &slot{cancel: cancel, groups: j.Groups, weight: j.Weight, grace: j.Grace(), since: s.now(), mono: time.Now(), est: est}
	for _, g := range j.Groups {
		s.activity(g).LastStart = s.now() // a forced start counts for the gaps of the others
	}
	s.mu.Unlock()

	run.JobID, run.Status, run.StartedAt = j.ID, store.StatusPending, time.Unix(s.now().Unix(), 0)
	if run.Input == nil {
		run.Input = store.InputOf(j)
	}
	if err := s.store.CreateRun(ctx, run); err != nil {
		s.release(j.ID)
		return nil, err
	}
	// The run is the runner's from now on: the caller gets a copy.
	started := *run
	s.execute(j, run, runCtx)
	return &started, nil
}

// execute runs a pending run, whose slot is taken, in the background.
func (s *Scheduler) execute(j *store.Job, run *store.Run, runCtx context.Context) {
	// logCtx is for the log and the store: it is not canceled with the run.
	logCtx := context.WithoutCancel(runCtx)
	if s.runContext != nil {
		logCtx = s.runContext(logCtx, run.ID)
	}
	s.log.InfoContext(logCtx, "job started", "job", j.Name, "run", run.ID, "trigger", run.Trigger)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.Wake() // its slots are free for the queue
		defer s.release(j.ID)
		// The run gives its process its input: what the job defined when it
		// started, or the input of the run it repeats.
		runJob := j
		if run.Input != nil {
			runJob = run.Input.With(j)
		}
		// A job with a check runs only when the check finds something to do;
		// a run that repeats one with items does not check again.
		ran := !s.checkFirst(runCtx, j, runJob, run)
		if ran {
			s.runner.Run(runCtx, runJob, run, func() error {
				// Mark the run running before the process starts: a run left
				// pending is then known to have done nothing.
				if err := s.store.SetRunStatus(context.Background(), run.ID, store.StatusRunning); err != nil {
					return err
				}
				// From now on, a run under a supervisor may go on without
				// the daemon (see shutdown).
				if k, ok := s.runner.(Keeper); ok && k.Keeps(run) {
					s.mu.Lock()
					if sl, ok := s.running[j.ID]; ok {
						sl.keeps = true
					}
					s.mu.Unlock()
				}
				if s.started != nil {
					s.started(j, run)
				}
				return nil
			})
		}
		if errors.Is(context.Cause(runCtx), errLeft) {
			return // the next daemon records it
		}
		s.complete(logCtx, j, run, ran)
	}()
}

// complete records a run whose process ended (ran: it had one, which a run
// whose check found nothing did not), and does what follows from it: the
// hooks, a retry, the items, the usage, the next run of a within job, the
// pruning of old runs. The files of its supervisor go once it is recorded.
func (s *Scheduler) complete(logCtx context.Context, j *store.Job, run *store.Run, ran bool) {
	before, err := s.store.JobFailureState(context.Background(), j.ID)
	if err != nil {
		s.log.ErrorContext(logCtx, "read failures", "job", j.Name, "err", err)
	}
	retried := false
	if err := s.store.FinishRun(context.Background(), run); err != nil {
		s.log.ErrorContext(logCtx, "record run", "job", j.Name, "run", run.ID, "err", err)
	} else {
		if run.LogPath != "" {
			supervise.Cleanup(run.LogPath)
			os.Remove(progressPath(run.LogPath))
		}
		if s.ended != nil {
			s.ended(j, run)
		}
		if now, err := s.store.GetJob(context.Background(), j.ID); err == nil && s.retry(logCtx, now, run) {
			retried = true // only the last attempt is told of
		} else if s.finished != nil {
			s.finished(j, run, before)
		}
	}
	s.markItems(j, run, retried)
	if ran {
		s.countUsage(j, run)
	}
	// The next run of a within job follows from this one. It is planned
	// while the job still counts as running, so that no check queues it
	// from the time set when this run was queued.
	if now, err := s.store.GetJob(context.Background(), j.ID); err == nil && now.Enabled && now.Schedule.IsWithin() {
		s.planNext(context.Background(), now)
	}
	s.log.InfoContext(logCtx, "job finished", "job", j.Name, "run", run.ID, "status", run.Status)
	s.prune(j)
}

// takeBack deals with the runs a daemon before left running: a run whose
// process goes on under its supervisor is taken back, holding its slots
// before the queue is looked at, and recorded when it ends; one whose
// process ended meanwhile is recorded now; the others are aborted, and run
// again if their jobs say so.
func (s *Scheduler) takeBack(ctx context.Context) error {
	left, err := s.store.RunningRuns(ctx)
	if err != nil {
		return err
	}
	k, _ := s.runner.(Keeper)
	var aborted int
	for _, r := range left {
		j, err := s.store.GetJob(ctx, r.JobID)
		if err != nil {
			j = nil // a job gone: its run is aborted
		}
		what := LeftGone
		runJob := j
		if j != nil && k != nil {
			if r.Input != nil {
				runJob = r.Input.With(j)
			}
			what = k.Left(runJob, r)
		}
		logCtx := ctx
		if s.runContext != nil {
			logCtx = s.runContext(ctx, r.ID)
		}
		switch what {
		case LeftEnded:
			s.log.InfoContext(logCtx, "recorded a run that ended while the daemon was stopped", "job", j.Name, "run", r.ID, "status", r.Status)
			s.complete(logCtx, j, r, true)
		case LeftRunning:
			s.adopt(ctx, logCtx, j, runJob, r)
		default:
			ar, err := s.store.AbortRun(ctx, r.ID, store.ErrorAbortedWhileRunning)
			if err != nil {
				return err
			}
			if r.LogPath != "" {
				supervise.Cleanup(r.LogPath)
			}
			aborted++
			if j != nil {
				s.retry(ctx, j, ar)
			}
		}
	}
	if aborted > 0 {
		s.log.Warn("marked runs left over from a previous daemon as aborted", "count", aborted)
	}
	return nil
}

// adopt takes back a run whose process goes on under its supervisor: it
// holds its slots as a run of this daemon, and is recorded once it ends,
// or stopped as one when asked.
func (s *Scheduler) adopt(ctx, logCtx context.Context, j, runJob *store.Job, r *store.Run) {
	runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	took := s.now().Sub(r.StartedAt)
	s.mu.Lock()
	s.running[j.ID] = &slot{cancel: cancel, groups: j.Groups, weight: j.Weight, grace: j.Grace(), since: r.StartedAt,
		mono: time.Now().Add(-took), est: s.firmP90(ctx, j.ID), keeps: true}
	s.mu.Unlock()
	s.log.InfoContext(logCtx, "took back a run going on under its supervisor", "job", j.Name, "run", r.ID, "started", r.StartedAt.Format(time.RFC3339))
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.Wake() // its slots are free for the queue
		defer s.release(j.ID)
		s.runner.(Keeper).Await(runCtx, runJob, r)
		if errors.Is(context.Cause(runCtx), errLeft) {
			return // the next daemon records it
		}
		s.complete(logCtx, j, r, true)
	}()
}

func (s *Scheduler) release(jobID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.running[jobID]; ok {
		r.cancel(nil)
		delete(s.running, jobID)
		for _, g := range r.groups {
			s.activity(g).LastEnd = s.now()
		}
	}
}

func (s *Scheduler) createRun(ctx context.Context, r *store.Run, adv *advance) error {
	if adv == nil {
		return s.store.CreateRun(ctx, r)
	}
	return s.store.CreateRunAndAdvance(ctx, r, adv.next)
}

func (s *Scheduler) recordSkipped(ctx context.Context, j *store.Job, trigger string, adv *advance, reason string) {
	s.recordSkippedRun(ctx, j, &store.Run{Trigger: trigger}, adv, reason)
}

// recordSkippedRun records run, of which the trigger (and what it missed)
// is given, as skipped for reason.
func (s *Scheduler) recordSkippedRun(ctx context.Context, j *store.Job, r *store.Run, adv *advance, reason string) {
	now := time.Unix(s.now().Unix(), 0)
	r.JobID, r.Status, r.StartedAt, r.FinishedAt, r.Error = j.ID, store.StatusSkipped, now, &now, reason
	if err := s.createRun(ctx, r, adv); err != nil {
		s.log.Error("record skipped run", "job", j.Name, "err", err)
		return
	}
	s.log.Info("job skipped", "job", j.Name, "reason", reason)
	s.prune(j)
}

func (s *Scheduler) prune(j *store.Job) {
	keep := s.history
	if j.History > 0 {
		keep = j.History
	}
	// The days are counted on the clock of the machine, not on s.now: the
	// run that prunes ends after the one that tests watch, while they move
	// their clock, and a day does not need the precision.
	var since time.Time
	if days := cmp.Or(j.HistoryDays, s.historyDays); days > 0 {
		since = time.Now().AddDate(0, 0, -days)
	}
	paths, err := s.store.PruneRuns(context.Background(), j.ID, keep, since)
	if err != nil {
		s.log.Error("prune runs", "job", j.Name, "err", err)
		return
	}
	s.runner.RemoveLogs(paths)
}

// Cancel stops the current run of a job, or takes its run out of the queue.
// It reports whether there was one.
func (s *Scheduler) Cancel(ctx context.Context, jobID int64) bool {
	if s.Stop(jobID, ErrCanceled) {
		return true
	}
	return s.dropQueued(ctx, jobID, store.StatusStopped, reasonCanceled, true)
}

// Stop stops the running run of a job, if any, recording why as its error:
// SIGTERM, then SIGKILL after the stop_grace of the job. It reports whether
// the job was running.
func (s *Scheduler) Stop(jobID int64, why error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, running := s.running[jobID]
	if running {
		r.cancel(why)
	}
	return running
}

// Paused takes the scheduled run of a job that was paused out of the queue,
// as skipped. A run started by hand stays: it is run whether or not the job
// is paused.
func (s *Scheduler) Paused(ctx context.Context, jobID int64) {
	s.dropQueued(ctx, jobID, store.StatusSkipped, reasonPaused, false)
}

// dropQueued takes the queued runs of a job out of the queue, the manual
// ones too if manual, and reports whether there were any.
func (s *Scheduler) dropQueued(ctx context.Context, jobID int64, status, reason string, manual bool) bool {
	runs, err := s.store.QueuedRuns(ctx)
	if err != nil {
		s.log.Error("list queued runs", "err", err)
		return false
	}
	found := false
	for _, q := range runs {
		if q.JobID != jobID || (q.Trigger == store.TriggerManual && !manual) {
			continue
		}
		if err := s.store.DropQueuedRun(ctx, q.ID, status, reason); err == nil {
			found = true
			s.log.Info("queued run dropped", "run", q.ID, "reason", reason)
		}
	}
	if found {
		s.mu.Lock()
		delete(s.waiting, jobID)
		s.mu.Unlock()
		s.Wake()
	}
	return found
}

// shutdown stops the runs as the daemon stops, and waits for them, up to
// their grace: all of them, or, unless a stop asked for it (KeepRuns), all
// but those that go on under their supervisors, which it leaves for the
// next daemon to take back.
func (s *Scheduler) shutdown() {
	keep := s.keepsRuns()
	s.mu.Lock()
	var (
		grace    time.Duration
		stopping []int64
	)
	for id, r := range s.running {
		if keep && r.keeps {
			s.log.Info("left a run going on under its supervisor, for the next daemon", "job_id", id)
			r.cancel(errLeft)
			continue
		}
		r.cancel(errDaemonStopping)
		grace = max(grace, r.grace)
		stopping = append(stopping, id)
	}
	s.mu.Unlock()
	// The runs left keep their goroutines, which end with the daemon.
	for deadline := time.Now().Add(grace + 5*time.Second); ; time.Sleep(20 * time.Millisecond) {
		s.mu.Lock()
		left := 0
		for _, id := range stopping {
			if _, ok := s.running[id]; ok {
				left++
			}
		}
		s.mu.Unlock()
		if left == 0 {
			return
		}
		if time.Now().After(deadline) {
			s.log.Warn("some runs did not stop in time", "count", left)
			return
		}
	}
}

// KeepRuns tells what the daemon does, when it stops before until, with
// the runs that go on under their supervisors: keep them, for the next
// daemon to take back (acron restart), or stop them (acron stop). Past
// until, or without it, it keeps them: a stop that does not say why comes
// from the service manager, or with the end of the session, where the
// processes stop anyway.
func (s *Scheduler) KeepRuns(keep bool, until time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopRuns, s.stopRunsUntil = !keep, until
}

func (s *Scheduler) keepsRuns() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.stopRuns || time.Now().After(s.stopRunsUntil)
}
