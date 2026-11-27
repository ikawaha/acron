package scheduler

import (
	"context"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// withinLookback is how many of the latest runs the plan of a within job
// reads. Past a few failures in a row, the wait is Within, so older runs do
// not change it; the latest success is read apart.
const withinLookback = 50

// PlanWithin tells when a job of a within schedule runs next, and by when,
// from its runs.
func PlanWithin(ctx context.Context, st *store.Store, j *store.Job) (schedule.Plan, error) {
	runs, err := st.ListRuns(ctx, j.ID, withinLookback)
	if err != nil {
		return schedule.Plan{}, err
	}
	sum, err := st.JobRunSummary(ctx, j.ID)
	if err != nil {
		return schedule.Plan{}, err
	}
	var (
		results []schedule.Result
		last    *time.Time
	)
	for _, r := range runs {
		switch {
		// A check that found nothing to do did the job: nothing was due.
		case r.Status == store.StatusNoItems:
			results = append(results, schedule.Result{Start: r.StartedAt, End: endOf(r), Success: true})
			if t := endOf(r); last == nil || t.After(*last) {
				last = &t
			}
		case r.Status == store.StatusSuccess:
			results = append(results, schedule.Result{Start: r.StartedAt, End: endOf(r), Success: true})
		case r.Failed():
			results = append(results, schedule.Result{Start: r.StartedAt, End: endOf(r), Retry: retryable(r)})
		}
		// Stopped, aborted and skipped runs did not do the work, and are
		// left out; queued and running ones have not ended.
	}
	if sum.LastSuccess != nil {
		if t := endOf(sum.LastSuccess); last == nil || t.After(*last) {
			last = &t
		}
	}
	plan, err := j.Schedule.PlanWithin(j.CreatedAt, results, last)
	if err != nil {
		return plan, err
	}
	// A deadline in a blackout window comes forward to its start, so that
	// the run is done before it.
	groups, err := st.ListGroups(ctx)
	if err != nil {
		return plan, err
	}
	bs, err := j.Blackouts(store.GroupMap(groups))
	if err != nil {
		return plan, err
	}
	plan.Deadline = bs.Start(plan.Deadline)
	return plan, nil
}

func endOf(r *store.Run) time.Time {
	if r.FinishedAt != nil {
		return *r.FinishedAt
	}
	return r.StartedAt
}

// retryable reports whether another run may fix a failure: not when a tool
// was denied, or the failure is permanent or of the settings of the job.
func retryable(r *store.Run) bool {
	return r.Status != store.StatusDenied && r.ErrorKind != store.ErrorPermanent && r.ErrorKind != store.ErrorConfig
}

// planNext sets the next run of an enabled job of a within schedule from its
// runs: the time its next run is queued, now at the earliest.
func (s *Scheduler) planNext(ctx context.Context, j *store.Job) {
	plan, err := PlanWithin(ctx, s.store, j)
	if err != nil {
		s.log.Error("plan the next run", "job", j.Name, "err", err)
		return
	}
	next := time.Unix(max(plan.Next.Unix(), s.now().Unix()), 0)
	if err := s.store.SetNextRun(ctx, j.ID, &next); err != nil {
		s.log.Error("set the next run", "job", j.Name, "err", err)
		return
	}
	j.NextRunAt = &next
}
