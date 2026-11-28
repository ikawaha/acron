package service

import (
	"context"
	"slices"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/store"
)

// ListQueue lists the runs that wait in the queue, in the order the
// scheduler looks at them, and the runs that take slots now.
func (s *Service) ListQueue(ctx context.Context) (*genjobs.Queue, error) {
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*store.Job, len(jobs))
	for _, j := range jobs {
		byID[j.ID] = j
	}
	queued, snap, err := s.queue(ctx)
	if err != nil {
		return nil, err
	}
	last, err := s.store.LastRuns(ctx)
	if err != nil {
		return nil, err
	}
	// The groups are told from the same look at the scheduler as the queue,
	// so that the slots in use agree with the running runs.
	groups, err := s.groupList(ctx, s.groupViewOf(jobs, queued, snap))
	if err != nil {
		return nil, err
	}
	res := &genjobs.Queue{Queued: []*genjobs.QueuedRun{}, Blocked: []*genjobs.QueuedRun{}, Running: []*genjobs.SlotRun{},
		Groups: groups.Groups, Undefined: groups.Undefined}
	for _, r := range queued {
		j, ok := byID[r.JobID]
		if !ok {
			continue // its file was removed; the scheduler drops the run
		}
		q := &genjobs.QueuedRun{
			Position: len(res.Queued) + 1,
			RunID:    r.ID,
			Job:      j.Name,
			Trigger:  r.Trigger,
			QueuedAt: formatTime(r.StartedAt),
			Groups:   nonNilStrings(j.Groups),
			Weight:   j.Weight,
		}
		if r.QueuedAt != nil {
			q.QueuedAt = formatTime(*r.QueuedAt)
		}
		w := snap.Waits[j.ID]
		q.Wait = toQueueWait(w)
		q.Reason = optional(w.Text(s.lang))
		if !w.Deadline.IsZero() {
			t, on := formatTime(w.Deadline), "skip"
			if j.Schedule.IsWithin() {
				on = "overdue"
			}
			q.Deadline, q.OnDeadline = &t, &on
		}
		q.HoldsBack = w.HoldsBack
		if w.Blocked() {
			// It cannot start until its job or group is changed: it takes no
			// place in the queue.
			q.Position = 0
			res.Blocked = append(res.Blocked, q)
			continue
		}
		res.Queued = append(res.Queued, q)
	}

	slices.SortFunc(res.Blocked, func(a, b *genjobs.QueuedRun) int { return int(a.RunID - b.RunID) })

	type running struct {
		since time.Time
		run   *genjobs.SlotRun
	}
	var rs []running
	for id, rr := range snap.Running {
		j, ok := byID[id]
		if !ok {
			continue
		}
		since := rr.Since
		sr := &genjobs.SlotRun{Job: j.Name, Groups: nonNilStrings(rr.Groups), Weight: rr.Weight}
		if r := last[id]; r != nil && (r.Status == store.StatusRunning || r.Status == store.StatusPending) {
			sr.RunID, sr.Trigger = &r.ID, &r.Trigger
			if since.IsZero() {
				since = r.StartedAt
			}
			timeout := j.TimeoutSec
			if r.Input != nil && r.Input.TimeoutSec > 0 {
				timeout = r.Input.TimeoutSec
			}
			if timeout > 0 {
				t := formatTime(r.StartedAt.Add(time.Duration(timeout) * time.Second))
				sr.TimeoutAt = &t
			}
		}
		sr.StartedAt = formatTime(since)
		rs = append(rs, running{since, sr})
	}
	slices.SortFunc(rs, func(a, b running) int {
		if c := a.since.Compare(b.since); c != 0 {
			return c
		}
		return compareStrings(a.run.Job, b.run.Job)
	})
	for _, r := range rs {
		res.Running = append(res.Running, r.run)
	}
	return res, nil
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// queue returns the queued runs in the order the scheduler last looked at
// them, those it has not looked at yet last, in the order they were queued,
// with the state of the scheduler at that time.
func (s *Service) queue(ctx context.Context) ([]*store.Run, scheduler.Queue, error) {
	snap := s.sched.Snapshot()
	runs, err := s.store.QueuedRuns(ctx)
	if err != nil {
		return nil, snap, err
	}
	pos := make(map[int64]int, len(snap.Order))
	for i, id := range snap.Order {
		pos[id] = i
	}
	slices.SortStableFunc(runs, func(a, b *store.Run) int {
		pa, oka := pos[a.JobID]
		pb, okb := pos[b.JobID]
		switch {
		case oka && okb:
			return pa - pb
		case oka:
			return -1
		case okb:
			return 1
		}
		return 0 // both new: the order they were queued, which QueuedRuns gives
	})
	return runs, snap, nil
}

// toQueueWait is why a queued run waits, in fields; nil while the scheduler
// has not looked at the run.
func toQueueWait(w scheduler.Wait) *genjobs.QueueWait {
	if w.Kind == "" {
		return nil
	}
	q := &genjobs.QueueWait{Kind: w.Kind, Group: optional(w.Group)}
	num := func(n int) *int {
		if n <= 0 {
			return nil
		}
		return &n
	}
	switch w.Kind {
	case scheduler.WaitSlots:
		used, max := w.Used, w.Max
		q.Used, q.Max = &used, &max
	case scheduler.WaitTooHeavy:
		q.Max, q.Weight = num(w.Max), num(w.Weight)
	case scheduler.WaitRetry:
		q.Attempt, q.MaxAttempts = num(w.Attempt), num(w.Max)
	}
	if !w.Until.IsZero() {
		t := formatTime(w.Until)
		q.Until = &t
	}
	return q
}
