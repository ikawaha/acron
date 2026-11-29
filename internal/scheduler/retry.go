package scheduler

import (
	"context"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// retry queues a run again of a run that ended, if the retry of its job says
// so, and reports whether it did. It runs with the input of the run. The run again waits Retry.Wait after the
// end of the run, plus up to a tenth of it (by the ID of the run), so that
// the runs again of many jobs do not start at once; then it takes its slots
// like any other. It is not queued when the next run on schedule comes
// first: that one runs instead.
func (s *Scheduler) retry(ctx context.Context, j *store.Job, run *store.Run) bool {
	if !j.Retry.RunsAgain(run) {
		return false
	}
	end := s.now()
	if run.FinishedAt != nil {
		end = *run.FinishedAt
	}
	wait := j.Retry.Wait(run.Attempt)
	wait += wait * time.Duration(run.ID%11) / 100
	at := time.Unix(end.Add(wait).Unix(), 0)
	if j.Enabled && j.NextRunAt != nil && !j.NextRunAt.After(at) {
		s.log.InfoContext(ctx, "not retried: the next run on schedule comes first", "job", j.Name, "run", run.ID, "next", j.NextRunAt)
		return false
	}
	first := run.RetryOf
	if first == 0 {
		first = run.ID
	}
	now := time.Unix(s.now().Unix(), 0)
	again := &store.Run{JobID: j.ID, Trigger: store.TriggerRetry, Status: store.StatusQueued, StartedAt: now,
		QueuedAt: &at, Attempt: run.Attempt + 1, RetryOf: first, NotBefore: &at, Input: run.Input}
	if len(run.FailedItems) > 0 && run.Input != nil {
		again.Input = run.Input.WithItems(run.FailedItems) // the items done are done
	}
	// Marked before it is recorded, like reserve, so that a check meanwhile
	// does not queue the job too.
	s.mu.Lock()
	s.waiting[j.ID] = Wait{Kind: WaitRetry, Attempt: again.Attempt, Max: j.Retry.MaxAttempts, Until: at}
	s.mu.Unlock()
	if err := s.store.CreateRun(ctx, again); err != nil {
		s.log.ErrorContext(ctx, "queue a retry", "job", j.Name, "run", run.ID, "err", err)
		s.mu.Lock()
		delete(s.waiting, j.ID)
		s.mu.Unlock()
		return false
	}
	s.log.InfoContext(ctx, "retry queued", "job", j.Name, "run", again.ID, "attempt", again.Attempt, "of", j.Retry.MaxAttempts, "at", at)
	s.Wake()
	return true
}
