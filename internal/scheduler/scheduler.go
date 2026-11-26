// Package scheduler runs jobs at their scheduled times.
//
// It does not rely on timers firing at the right moment: Go timers may not
// advance while the machine sleeps, so the scheduler wakes up periodically and
// compares the wall clock with each job's next run time instead.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

const (
	// tick is how often the scheduler checks for due jobs.
	tick = 30 * time.Second
	// grace is how late a run may start and still count as on time.
	// A run later than this was missed (the machine slept or the daemon was down).
	grace = 2 * time.Minute
	// keepRuns is the number of runs kept per job; older runs and their logs are deleted.
	keepRuns = 100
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
	reasonCanceled    = "canceled before it started"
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
	runner *Runner
	log    *slog.Logger
	now    func() time.Time

	wake    chan struct{}
	admitMu sync.Locker // one admit at a time

	mu      sync.Locker      // guards running and waiting
	running map[int64]*slot  // job ID -> its current run
	waiting map[int64]string // job ID -> why its queued run waits; "" until admit has looked at it
	wg      sync.WaitGroup
}

// slot is a running run: the slots it takes, and how to stop it.
type slot struct {
	cancel context.CancelFunc
	groups []string
	weight int
}

// Option configures a Scheduler.
type Option func(*Scheduler)

// WithLocks makes the scheduler take its locks from newLock, by name ("mu",
// which guards the running and waiting runs, and "admit", held while the
// queue is checked), instead of using sync.Mutex. Tests use it to let a
// simulation decide the order in which goroutines take them.
func WithLocks(newLock func(name string) sync.Locker) Option {
	return func(s *Scheduler) {
		s.mu = newLock("mu")
		s.admitMu = newLock("admit")
	}
}

// New creates a scheduler.
func New(st *store.Store, runner *Runner, log *slog.Logger, opts ...Option) *Scheduler {
	s := &Scheduler{
		store:   st,
		runner:  runner,
		log:     log,
		now:     func() time.Time { return time.Now().Round(0) }, // wall clock only
		wake:    make(chan struct{}, 1),
		mu:      &sync.Mutex{},
		admitMu: &sync.Mutex{},
		running: map[int64]*slot{},
		waiting: map[int64]string{},
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Wake asks the scheduler to check for due jobs and the queue now, e.g.
// after a job or a group changed, or a run ended.
func (s *Scheduler) Wake() {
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
func (s *Scheduler) Queued(jobID int64) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reason, ok := s.waiting[jobID]
	return reason, ok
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
	// the queue. Those that left it did, or may have.
	if n, err := s.store.AbortRunning(ctx); err != nil {
		return fmt.Errorf("abort stale runs: %w", err)
	} else if n > 0 {
		s.log.Warn("marked runs left over from a previous daemon as aborted", "count", n)
	}
	if err := s.initNextRuns(ctx); err != nil {
		return err
	}

	// Know the runs that wait before checking for due jobs, so that a due
	// job whose run waits is not queued twice.
	s.admit(ctx)
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		s.step(ctx)
		select {
		case <-ctx.Done():
			s.shutdown()
			return nil
		case <-t.C:
		case <-s.wake:
		}
	}
}

// Check does once what the scheduler does at each tick: it queues the due
// jobs and starts the queued runs that can start.
func (s *Scheduler) Check(ctx context.Context) { s.step(ctx) }

// step queues the due jobs and starts the queued runs that can.
func (s *Scheduler) step(ctx context.Context) {
	s.checkDue(ctx)
	s.admit(ctx)
}

// initNextRuns sets the next run of enabled jobs that have none (e.g. jobs whose schedule was fixed by hand).
func (s *Scheduler) initNextRuns(ctx context.Context) error {
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	for _, j := range jobs {
		if !j.Enabled || j.NextRunAt != nil {
			continue
		}
		next, err := schedule.Next(j.Schedule, now)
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
	for _, j := range jobs {
		if !j.Enabled || j.NextRunAt == nil || j.NextRunAt.After(now) {
			continue
		}
		s.dispatch(ctx, j, now)
	}
}

// dispatch handles a due job: it queues a run, or records why it was skipped, and advances its next run.
func (s *Scheduler) dispatch(ctx context.Context, j *store.Job, now time.Time) {
	next, err := schedule.Next(j.Schedule, now)
	if err != nil {
		s.log.Error("invalid schedule; pausing job", "job", j.Name, "err", err)
		j.Enabled = false
		j.NextRunAt = nil
		if err := s.store.SetJobState(ctx, j.ID, false, nil); err != nil {
			s.log.Error("pause job", "job", j.Name, "err", err)
		}
		return
	}
	// The next run time moves forward in the same transaction that records
	// this run (or its skip). If recording fails, the time stays due and the
	// next check tries again. A schedule with no more runs (once) is paused
	// in the same way, and the job stays with its runs.
	adv := &advance{next}
	trigger := store.TriggerSchedule
	if late := now.Sub(*j.NextRunAt); late > grace {
		if j.CatchUp == store.CatchUpSkip {
			s.recordSkipped(ctx, j, store.TriggerCatchUp, adv,
				fmt.Sprintf("missed the run due at %s (catch_up=skip)", j.NextRunAt.Format(time.RFC3339)))
			return
		}
		trigger = store.TriggerCatchUp
	}
	switch err := s.reserve(j.ID); {
	case errors.Is(err, ErrAlreadyRunning):
		s.recordSkipped(ctx, j, trigger, adv, "previous run is still running")
	case errors.Is(err, ErrAlreadyQueued):
		s.recordSkipped(ctx, j, trigger, adv, "previous run is still queued")
	default:
		if _, err := s.enqueue(ctx, j, trigger, adv); err != nil {
			s.log.Error("queue job", "job", j.Name, "err", err)
		}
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
	s.waiting[jobID] = ""
	return nil
}

// enqueue records a queued run of a job that reserve marked. A scheduled run
// passes adv, a manual run nil. If the run cannot be recorded, the mark goes.
func (s *Scheduler) enqueue(ctx context.Context, j *store.Job, trigger string, adv *advance) (*store.Run, error) {
	now := time.Unix(s.now().Unix(), 0)
	run := &store.Run{JobID: j.ID, Trigger: trigger, Status: store.StatusQueued, StartedAt: now, QueuedAt: &now}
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
	if force {
		return s.startRun(ctx, j, store.TriggerManual)
	}
	if err := s.reserve(j.ID); err != nil {
		return nil, err
	}
	run, err := s.enqueue(ctx, j, store.TriggerManual, nil)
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

// admit starts the queued runs whose groups have free slots, in the order
// they were queued, and drops those of jobs that were paused or removed.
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

	type drop struct {
		run    *store.Run
		reason string
	}
	var (
		drops  []drop
		starts []admission
	)
	s.mu.Lock()
	usage := s.usage()
	blocked := map[string]bool{} // groups in which an earlier run waits
	// The marks are updated for the runs read here only: a job reserved
	// after they were read keeps its mark, as its run is not recorded yet.
	waiting := s.waiting
	for _, r := range runs {
		j, ok := byID[r.JobID]
		if !ok {
			drops = append(drops, drop{r, reasonFileRemoved})
			delete(waiting, r.JobID)
			continue
		}
		if _, busy := s.running[j.ID]; busy {
			waiting[j.ID] = "the job is running" // started by hand with force
			continue
		}
		if reason, stuck := fits(j, groups, usage, blocked); reason != "" {
			waiting[j.ID] = reason
			for _, g := range stuck {
				blocked[g] = true
			}
			continue
		}
		for _, g := range j.Groups {
			usage[g] += j.Weight
		}
		runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		s.running[j.ID] = &slot{cancel: cancel, groups: j.Groups, weight: j.Weight}
		delete(waiting, j.ID)
		starts = append(starts, admission{j, r, runCtx})
	}
	s.mu.Unlock()

	for _, d := range drops {
		if err := s.store.DropQueuedRun(ctx, d.run.ID, store.StatusSkipped, d.reason); err != nil && !errors.Is(err, store.ErrNotQueued) {
			s.log.Error("drop queued run", "run", d.run.ID, "err", err)
			continue
		}
		s.log.Info("queued run dropped", "run", d.run.ID, "reason", d.reason)
	}
	for _, a := range starts {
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

// fits tells why a job cannot take its slots now, and the groups in which
// it waits for slots; an empty reason means it can.
func fits(j *store.Job, groups map[string]*store.Group, usage map[string]int, blocked map[string]bool) (string, []string) {
	var (
		reason string
		stuck  []string
	)
	why := func(format string, args ...any) {
		if reason == "" {
			reason = fmt.Sprintf(format, args...)
		}
	}
	for _, name := range j.Groups {
		g, ok := groups[name]
		switch {
		case !ok:
			why("group %s is not defined", name)
		case j.Weight > g.MaxConcurrent:
			// It never fits: it does not hold up the others.
			why("the job takes %d slots, but group %s has %d", j.Weight, name, g.MaxConcurrent)
		case blocked[name]:
			why("an earlier run waits for group %s", name)
			stuck = append(stuck, name)
		case usage[name]+j.Weight > g.MaxConcurrent:
			why("group %s: %d of %d slots in use", name, usage[name], g.MaxConcurrent)
			stuck = append(stuck, name)
		}
	}
	return reason, stuck
}

// advance is the move of a job to its next run time, saved together with a
// scheduled run. A nil next means the schedule has no more runs.
type advance struct{ next *time.Time }

// startRun records a manual run and starts it at once, whatever the slots
// of its groups.
func (s *Scheduler) startRun(ctx context.Context, j *store.Job, trigger string) (*store.Run, error) {
	s.mu.Lock()
	if _, ok := s.running[j.ID]; ok {
		s.mu.Unlock()
		return nil, ErrAlreadyRunning
	}
	// Runs outlive the request that started them; they stop only on timeout or shutdown.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.running[j.ID] = &slot{cancel: cancel, groups: j.Groups, weight: j.Weight}
	s.mu.Unlock()

	run := &store.Run{JobID: j.ID, Trigger: trigger, Status: store.StatusPending, StartedAt: time.Unix(s.now().Unix(), 0)}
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
	s.log.Info("job started", "job", j.Name, "run", run.ID, "trigger", run.Trigger)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.Wake() // its slots are free for the queue
		defer s.release(j.ID)
		s.runner.Run(runCtx, j, run, func() error {
			// Mark the run running before the process starts: a run left
			// pending is then known to have done nothing.
			return s.store.SetRunStatus(context.Background(), run.ID, store.StatusRunning)
		})
		if err := s.store.FinishRun(context.Background(), run); err != nil {
			s.log.Error("record run", "job", j.Name, "run", run.ID, "err", err)
		}
		s.log.Info("job finished", "job", j.Name, "run", run.ID, "status", run.Status)
		s.prune(j)
	}()
}

func (s *Scheduler) release(jobID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.running[jobID]; ok {
		r.cancel()
		delete(s.running, jobID)
	}
}

func (s *Scheduler) createRun(ctx context.Context, r *store.Run, adv *advance) error {
	if adv == nil {
		return s.store.CreateRun(ctx, r)
	}
	return s.store.CreateRunAndAdvance(ctx, r, adv.next)
}

func (s *Scheduler) recordSkipped(ctx context.Context, j *store.Job, trigger string, adv *advance, reason string) {
	now := time.Unix(s.now().Unix(), 0)
	r := &store.Run{JobID: j.ID, Trigger: trigger, Status: store.StatusSkipped, StartedAt: now, FinishedAt: &now, Error: reason}
	if err := s.createRun(ctx, r, adv); err != nil {
		s.log.Error("record skipped run", "job", j.Name, "err", err)
		return
	}
	s.log.Info("job skipped", "job", j.Name, "reason", reason)
}

func (s *Scheduler) prune(j *store.Job) {
	paths, err := s.store.PruneRuns(context.Background(), j.ID, keepRuns)
	if err != nil {
		s.log.Error("prune runs", "job", j.Name, "err", err)
		return
	}
	s.runner.RemoveLogs(paths)
}

// Cancel stops the current run of a job, or takes its run out of the queue.
// It reports whether there was one.
func (s *Scheduler) Cancel(ctx context.Context, jobID int64) bool {
	s.mu.Lock()
	r, running := s.running[jobID]
	if running {
		r.cancel()
	}
	s.mu.Unlock()
	if running {
		return true
	}
	return s.dropQueued(ctx, jobID, store.StatusAborted, reasonCanceled, true)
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

func (s *Scheduler) shutdown() {
	s.mu.Lock()
	for _, r := range s.running {
		r.cancel()
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		s.log.Warn("some runs did not stop in time")
	}
}
