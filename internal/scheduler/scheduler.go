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

// ErrAlreadyRunning is returned by RunNow when the job is already running.
var ErrAlreadyRunning = errors.New("job is already running")

// Scheduler checks for due jobs and runs them.
type Scheduler struct {
	store  *store.Store
	runner *Runner
	log    *slog.Logger
	now    func() time.Time

	wake chan struct{}

	mu      sync.Mutex
	running map[int64]context.CancelFunc // job ID -> cancel of its current run
	wg      sync.WaitGroup
}

// New creates a scheduler.
func New(st *store.Store, runner *Runner, log *slog.Logger) *Scheduler {
	return &Scheduler{
		store:   st,
		runner:  runner,
		log:     log,
		now:     func() time.Time { return time.Now().Round(0) }, // wall clock only
		wake:    make(chan struct{}, 1),
		running: map[int64]context.CancelFunc{},
	}
}

// Wake asks the scheduler to check for due jobs now, e.g. after a job changed.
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

// Run runs the scheduler until ctx is canceled, then cancels the running jobs and waits for them.
func (s *Scheduler) Run(ctx context.Context) error {
	if n, err := s.store.AbortRunning(ctx); err != nil {
		return fmt.Errorf("abort stale runs: %w", err)
	} else if n > 0 {
		s.log.Warn("marked runs left over from a previous daemon as aborted", "count", n)
	}
	if err := s.initNextRuns(ctx); err != nil {
		return err
	}

	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		s.checkDue(ctx)
		select {
		case <-ctx.Done():
			s.shutdown()
			return nil
		case <-t.C:
		case <-s.wake:
		}
	}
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

// dispatch handles a due job: it starts it, or records why it was skipped, and advances its next run.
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
	trigger := store.TriggerSchedule
	if late := now.Sub(*j.NextRunAt); late > grace {
		if j.CatchUp == store.CatchUpSkip {
			s.recordSkipped(ctx, j, store.TriggerCatchUp, &advance{next},
				fmt.Sprintf("missed the run due at %s (catch_up=skip)", j.NextRunAt.Format(time.RFC3339)))
			return
		}
		trigger = store.TriggerCatchUp
	}
	if _, err := s.startRun(ctx, j, trigger, &advance{next}); errors.Is(err, ErrAlreadyRunning) {
		s.recordSkipped(ctx, j, trigger, &advance{next}, "previous run is still running")
	} else if err != nil {
		s.log.Error("start job", "job", j.Name, "err", err)
	}
}

// RunNow starts a job immediately, regardless of its schedule and whether it is paused.
func (s *Scheduler) RunNow(ctx context.Context, j *store.Job) (*store.Run, error) {
	return s.startRun(ctx, j, store.TriggerManual, nil)
}

// advance is the move of a job to its next run time, saved together with a
// scheduled run. A nil next means the schedule has no more runs.
type advance struct{ next *time.Time }

// startRun records a pending run and starts it. A scheduled run passes adv,
// a manual run nil.
func (s *Scheduler) startRun(ctx context.Context, j *store.Job, trigger string, adv *advance) (*store.Run, error) {
	s.mu.Lock()
	if _, ok := s.running[j.ID]; ok {
		s.mu.Unlock()
		return nil, ErrAlreadyRunning
	}
	// Runs outlive the request that started them; they stop only on timeout or shutdown.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.running[j.ID] = cancel
	s.mu.Unlock()

	run := &store.Run{JobID: j.ID, Trigger: trigger, Status: store.StatusPending, StartedAt: time.Unix(s.now().Unix(), 0)}
	if err := s.createRun(ctx, run, adv); err != nil {
		s.release(j.ID)
		return nil, err
	}
	s.log.Info("job started", "job", j.Name, "run", run.ID, "trigger", trigger)

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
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
	return run, nil
}

func (s *Scheduler) release(jobID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel, ok := s.running[jobID]; ok {
		cancel()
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

// Cancel stops the current run of a job, if any.
func (s *Scheduler) Cancel(jobID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cancel, ok := s.running[jobID]
	if ok {
		cancel()
	}
	return ok
}

func (s *Scheduler) shutdown() {
	s.mu.Lock()
	for _, cancel := range s.running {
		cancel()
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
