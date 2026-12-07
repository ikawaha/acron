package service

import (
	"context"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/store"
)

// maxPlanned is the most planned runs the timeline gives a job: a job every
// minute over 42 hours would have thousands.
const maxPlanned = 200

// maxRuns is the most finished runs in the span the timeline gives a job one
// by one; past it, they come in bins. A job every minute has 1440 a day, too
// many for the dashboard to draw and the API to send every few seconds.
const maxRuns = 200

// binsPerSpan is how many slices of time the bins of a job divide the span
// into: about one a few pixels wide on a screen.
const binsPerSpan = 600

// binGapsPerSpan sets the longest gap between runs that a bin bridges, as a
// part of the span (a 200th: 7 minutes of a day, 50 of a week), a few pixels
// on a screen.
const binGapsPerSpan = 200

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
	byName := make(map[string]*genjobs.Job, len(views))
	for _, v := range views {
		byName[v.Name] = v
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
		v := byName[j.Name]
		tj := &genjobs.TimelineJob{Name: j.Name, Groups: nonNilStrings(j.Groups), State: v.State, Acknowledged: v.Acknowledged != nil,
			Runs: make([]*genjobs.TimelineRun, 0, len(byJob[j.ID])), Bins: []*genjobs.TimelineBin{}, Planned: s.planned(ctx, j, now, to)}
		if ok {
			m := int(est.Median / time.Second)
			tj.MedianSeconds = &m
		}
		jobRuns := byJob[j.ID]
		if finishedCount(jobRuns) > maxRuns {
			tj.Bins = binRuns(jobRuns, from, to)
		}
		for _, r := range jobRuns {
			if len(tj.Bins) > 0 && r.FinishedAt != nil {
				continue
			}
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
		next, err := j.Next(t)
		if err != nil || next == nil {
			break
		}
		t = *next
	}
	return res
}

// worse ranks the statuses of finished runs for a bin: the bin shows the
// worst of its runs, so that a failure among successes is seen.
var worse = map[string]int{
	store.StatusFailed: 7, store.StatusTimeout: 6, store.StatusDenied: 5, store.StatusAborted: 4,
	store.StatusStopped: 3, store.StatusSuccess: 2, store.StatusNoItems: 1, store.StatusSkipped: 0,
}

// failure tells the statuses a bin counts as failed.
func failure(status string) bool {
	return status == store.StatusFailed || status == store.StatusTimeout || status == store.StatusDenied || status == store.StatusAborted
}

func finishedCount(runs []*store.Run) int {
	n := 0
	for _, r := range runs {
		if r.FinishedAt != nil {
			n++
		}
	}
	return n
}

// runBin is the finished runs of a job in a slice of the span, or in slices
// next to each other.
type runBin struct {
	from, to  time.Time
	runs      int
	failed    int
	status    string
	runID     int64 // the last run
	failRunID int64 // the last run that failed
}

func (b *runBin) add(r *store.Run) {
	if b.runs == 0 || r.StartedAt.Before(b.from) {
		b.from = r.StartedAt
	}
	if b.runs == 0 || r.FinishedAt.After(b.to) {
		b.to = *r.FinishedAt
	}
	if b.runs == 0 || worse[r.Status] > worse[b.status] {
		b.status = r.Status
	}
	b.runs++
	b.runID = max(b.runID, r.ID)
	if failure(r.Status) {
		b.failed++
		b.failRunID = max(b.failRunID, r.ID)
	}
}

func (b *runBin) join(o *runBin) {
	if o.from.Before(b.from) {
		b.from = o.from
	}
	if o.to.After(b.to) {
		b.to = o.to
	}
	b.runs += o.runs
	b.failed += o.failed
	b.runID = max(b.runID, o.runID)
	b.failRunID = max(b.failRunID, o.failRunID)
}

// binRuns gathers the finished runs of a job by the slice of the span in
// which they started, then joins the slices that follow each other with the
// same worst status and a short gap between them, so that a day of
// successes every minute is one bar and a failure among them its own.
func binRuns(runs []*store.Run, from, to time.Time) []*genjobs.TimelineBin {
	width := to.Sub(from) / binsPerSpan
	if width <= 0 {
		width = time.Second
	}
	slices := make([]runBin, binsPerSpan)
	for _, r := range runs {
		if r.FinishedAt == nil {
			continue
		}
		// A run that started before the span (and ended in it) goes in the first slice.
		i := min(max(int(r.StartedAt.Sub(from)/width), 0), binsPerSpan-1)
		slices[i].add(r)
	}
	res := []*genjobs.TimelineBin{}
	var cur *runBin
	flush := func() {
		if cur == nil {
			return
		}
		id := cur.runID
		if cur.failRunID != 0 {
			id = cur.failRunID
		}
		res = append(res, &genjobs.TimelineBin{From: formatTime(cur.from), To: formatTime(cur.to),
			Runs: cur.runs, Failed: cur.failed, Status: cur.status, RunID: id})
		cur = nil
	}
	gap := to.Sub(from) / binGapsPerSpan
	for i := range slices {
		b := &slices[i]
		switch {
		case b.runs == 0:
		case cur != nil && b.status == cur.status && b.from.Sub(cur.to) <= gap:
			cur.join(b)
		default:
			flush()
			c := *b
			cur = &c
		}
	}
	flush()
	return res
}
