package service

import (
	"context"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/store"
)

// maxPlanned is the most planned runs the timeline gives a job: a job every
// minute over 42 hours would have thousands.
const maxPlanned = 200

// ListTimeline lists the runs of all jobs over the last hours, and the runs
// planned for a quarter of that after now.
func (s *Service) ListTimeline(ctx context.Context, p *genjobs.ListTimelinePayload) (*genjobs.Timeline, error) {
	now := s.now()
	span := time.Duration(p.Hours) * time.Hour
	from, to := now.Add(-span), now.Add(span/4)
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return nil, err
	}
	views, err := s.allJobs(ctx)
	if err != nil {
		return nil, err
	}
	state := make(map[string]string, len(views))
	for _, v := range views {
		state[v.Name] = v.State
	}
	runs, err := s.store.RunsBetween(ctx, from, to)
	if err != nil {
		return nil, err
	}
	byJob := map[int64][]*store.Run{}
	for _, r := range runs {
		byJob[r.JobID] = append(byJob[r.JobID], r)
	}
	res := &genjobs.Timeline{From: formatTime(from), Now: formatTime(now), To: formatTime(to), Jobs: make([]*genjobs.TimelineJob, 0, len(jobs))}
	for _, j := range jobs {
		est, ok, err := s.estimateOf(ctx, j.ID)
		if err != nil {
			return nil, err
		}
		tj := &genjobs.TimelineJob{Name: j.Name, Groups: nonNilStrings(j.Groups), State: state[j.Name],
			Runs: make([]*genjobs.TimelineRun, 0, len(byJob[j.ID])), Planned: s.planned(ctx, j, now, to)}
		if ok {
			m := int(est.Median / time.Second)
			tj.MedianSeconds = &m
		}
		for _, r := range byJob[j.ID] {
			tr := &genjobs.TimelineRun{ID: r.ID, Status: r.Status, Trigger: r.Trigger, StartedAt: formatTime(r.StartedAt),
				DurationNote: durationNote(r, est, ok)}
			if r.QueuedAt != nil {
				t := formatTime(*r.QueuedAt)
				tr.QueuedAt = &t
			}
			if r.FinishedAt != nil {
				t := formatTime(*r.FinishedAt)
				tr.FinishedAt = &t
			}
			tj.Runs = append(tj.Runs, tr)
		}
		res.Jobs = append(res.Jobs, tj)
	}
	return res, nil
}

// planned lists the runs of a job planned from now until to: the times of
// its schedule from its next run, or for a within schedule the span in which
// its next run comes. None while it is paused.
func (s *Service) planned(ctx context.Context, j *store.Job, now, to time.Time) []*genjobs.TimelinePlan {
	res := []*genjobs.TimelinePlan{}
	if !j.Enabled {
		return res
	}
	if j.Schedule.IsWithin() {
		plan, err := scheduler.PlanWithin(ctx, s.store, j)
		if err != nil {
			return res
		}
		at := plan.Next
		if at.Before(now) {
			at = now
		}
		if at.Before(to) {
			d := formatTime(plan.Deadline)
			res = append(res, &genjobs.TimelinePlan{At: formatTime(at), Deadline: &d})
		}
		return res
	}
	if j.NextRunAt == nil {
		return res
	}
	t := *j.NextRunAt
	for len(res) < maxPlanned && t.Before(to) {
		res = append(res, &genjobs.TimelinePlan{At: formatTime(t)})
		next, err := schedule.Next(j.Schedule, t)
		if err != nil || next == nil {
			break
		}
		t = *next
	}
	return res
}
