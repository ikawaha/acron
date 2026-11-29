package service

import (
	"context"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

func TestListTimeline(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Truncate(time.Minute)
	s, st := newTestService(t, now)
	create := func(name, sched string, paused bool) int64 {
		t.Helper()
		sp := onceSpec(t, "daily 09:00")
		sp.Name, sp.Schedule, sp.Paused = name, apiSchedule(sched), paused
		if _, err := s.Create(ctx, sp); err != nil {
			t.Fatal(err)
		}
		return mustJob(t, st, name).ID
	}
	every := create("every", "every 30m", false)
	create("paused", "every 30m", true)
	create("within", "within 1h", false)
	add := func(id int64, status string, start time.Time, took time.Duration, queued *time.Time) int64 {
		t.Helper()
		r := &store.Run{JobID: id, Trigger: store.TriggerSchedule, Status: status, StartedAt: start, QueuedAt: queued}
		if took >= 0 {
			end := start.Add(took)
			r.FinishedAt = &end
		}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	add(every, store.StatusSuccess, now.Add(-30*time.Hour), time.Minute, nil) // before the span
	q := now.Add(-3 * time.Hour)
	in := add(every, store.StatusFailed, now.Add(-2*time.Hour), time.Minute, &q)
	across := add(every, store.StatusSuccess, now.Add(-24*time.Hour-time.Minute), 2*time.Minute, nil) // ends in it
	running := add(every, store.StatusRunning, now.Add(-time.Minute), -1, nil)

	tl, err := s.ListTimeline(ctx, &genjobs.ListTimelinePayload{Hours: 24})
	if err != nil {
		t.Fatal(err)
	}
	if tl.From != formatTime(now.Add(-24*time.Hour)) || tl.To != formatTime(now.Add(6*time.Hour)) {
		t.Errorf("span %s - %s", tl.From, tl.To)
	}
	jobs := map[string]*genjobs.TimelineJob{}
	for _, j := range tl.Jobs {
		jobs[j.Name] = j
	}
	var ids []int64
	for _, r := range jobs["every"].Runs {
		ids = append(ids, r.ID)
	}
	if len(ids) != 3 || ids[0] != in && ids[0] != across {
		t.Errorf("runs of every = %v, want %d, %d, %d", ids, across, in, running)
	}
	for _, r := range jobs["every"].Runs {
		if r.ID == in && (r.QueuedAt == nil || r.FinishedAt == nil) || r.ID == running && r.FinishedAt != nil {
			t.Errorf("run %+v", r)
		}
	}
	// Every 30 minutes from the next run, before the end of the span: 11 when
	// now is on :00 or :30 (the next run is 30 minutes away), 12 otherwise.
	next := mustJob(t, st, "every").NextRunAt
	want := 0
	for at := *next; at.Before(now.Add(6 * time.Hour)); at = at.Add(30 * time.Minute) {
		want++
	}
	if n := len(jobs["every"].Planned); n != want || want < 11 || jobs["every"].Planned[0].At != formatTime(*next) {
		t.Errorf("planned runs of every = %d from %s, want %d from %s", n, jobs["every"].Planned[0].At, want, formatTime(*next))
	}
	if jobs["every"].MedianSeconds == nil || *jobs["every"].MedianSeconds != 90 {
		t.Errorf("median of every = %v, want 90 (of 1m and 2m)", jobs["every"].MedianSeconds)
	}
	if n := len(jobs["paused"].Planned); n != 0 || jobs["paused"].State != "paused" {
		t.Errorf("paused: %d planned, state %s", n, jobs["paused"].State)
	}
	if p := jobs["within"].Planned; len(p) != 1 || p[0].Deadline == nil {
		t.Errorf("within planned = %+v", p)
	}

	// 1 hour: only the running run; planned for 15 minutes.
	tl, err = s.ListTimeline(ctx, &genjobs.ListTimelinePayload{Hours: 1})
	if err != nil {
		t.Fatal(err)
	}
	if tl.To != formatTime(now.Add(15*time.Minute)) {
		t.Errorf("1 hour: to %s", tl.To)
	}
	for _, j := range tl.Jobs {
		if j.Name == "every" && (len(j.Runs) != 1 || j.Runs[0].ID != running) {
			t.Errorf("runs in 1 hour = %+v", j.Runs)
		}
	}

	// 6 hours: the run 2 hours ago is in it, the one 24 hours ago is not.
	tl, err = s.ListTimeline(ctx, &genjobs.ListTimelinePayload{Hours: 6})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range tl.Jobs {
		if j.Name == "every" && len(j.Runs) != 2 {
			t.Errorf("runs in 6 hours = %d", len(j.Runs))
		}
	}
}
