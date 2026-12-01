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

func TestTimelineBins(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Truncate(time.Minute)
	s, st := newTestService(t, now)
	sp := onceSpec(t, "daily 09:00")
	sp.Name, sp.Schedule = "busy", apiSchedule("every 5m")
	if _, err := s.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	sp = onceSpec(t, "daily 09:00")
	sp.Name, sp.Schedule = "calm", apiSchedule("every 1h")
	if _, err := s.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	busy, calm := mustJob(t, st, "busy").ID, mustJob(t, st, "calm").ID
	add := func(id int64, status string, start time.Time, finished bool) int64 {
		t.Helper()
		r := &store.Run{JobID: id, Trigger: store.TriggerSchedule, Status: status, StartedAt: start}
		if finished {
			end := start.Add(30 * time.Second)
			r.FinishedAt = &end
		}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	// busy: every 5 minutes over 24 hours (288 runs, more than maxRuns), one
	// of them failed 10 hours ago, and one running now.
	var failed int64
	finished := 0
	for at := now.Add(-24 * time.Hour).Add(time.Minute); at.Before(now.Add(-time.Minute)); at = at.Add(5 * time.Minute) {
		finished++
		if failed == 0 && at.After(now.Add(-10*time.Hour)) {
			failed = add(busy, store.StatusFailed, at, true)
			continue
		}
		add(busy, store.StatusSuccess, at, true)
	}
	running := add(busy, store.StatusRunning, now.Add(-30*time.Second), false)
	// calm: every hour (24 runs), drawn one by one.
	for at := now.Add(-24 * time.Hour).Add(2 * time.Minute); at.Before(now); at = at.Add(time.Hour) {
		add(calm, store.StatusSuccess, at, true)
	}

	tl, err := s.ListTimeline(ctx, &genjobs.ListTimelinePayload{Hours: 24})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range tl.Jobs {
		switch j.Name {
		case "busy":
			if len(j.Runs) != 1 || j.Runs[0].ID != running {
				t.Errorf("busy: runs %d, want the running one", len(j.Runs))
			}
			var statuses []string
			runs, nfailed := 0, 0
			for _, b := range j.Bins {
				statuses = append(statuses, b.Status)
				runs += b.Runs
				nfailed += b.Failed
				if b.Status == store.StatusFailed && b.RunID != failed {
					t.Errorf("failed bin opens run %d, want %d", b.RunID, failed)
				}
			}
			if len(statuses) != 3 || statuses[0] != "success" || statuses[1] != "failed" || statuses[2] != "success" {
				t.Errorf("busy: bins %v, want success, failed, success", statuses)
			}
			if runs != finished || nfailed != 1 {
				t.Errorf("busy: %d runs, %d failed in bins, want %d and 1", runs, nfailed, finished)
			}
		case "calm":
			if len(j.Bins) != 0 || len(j.Runs) != 24 {
				t.Errorf("calm: %d bins, %d runs, want 0 and 24", len(j.Bins), len(j.Runs))
			}
		}
	}
}

func TestBinRuns(t *testing.T) {
	to := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	from := to.Add(-7 * 24 * time.Hour)
	run := func(id int64, status string, start time.Time, took time.Duration) *store.Run {
		end := start.Add(took)
		return &store.Run{ID: id, Status: status, StartedAt: start, FinishedAt: &end}
	}
	// Every 30 minutes over 7 days, all successes: the gaps (29 minutes) are
	// shorter than the gap a bin bridges (50 minutes), so one bar.
	var runs []*store.Run
	id := int64(0)
	for at := from; at.Before(to); at = at.Add(30 * time.Minute) {
		id++
		runs = append(runs, run(id, store.StatusSuccess, at, time.Minute))
	}
	if bins := binRuns(runs, from, to); len(bins) != 1 || bins[0].Runs != len(runs) || bins[0].RunID != id {
		t.Errorf("every 30m over 7 days: %d bins, want 1 of %d runs", len(bins), len(runs))
	}
	// A day without runs in the middle splits the bar.
	var split []*store.Run
	for _, r := range runs {
		if d := r.StartedAt.Sub(from); d < 3*24*time.Hour || d >= 4*24*time.Hour {
			split = append(split, r)
		}
	}
	if bins := binRuns(split, from, to); len(bins) != 2 {
		t.Errorf("with a day without runs: %d bins, want 2", len(bins))
	}
	// A skipped run and a success in one slice show as the success; a timeout
	// and a failure as the failure, counted as two failed runs.
	at := from.Add(time.Hour)
	bins := binRuns([]*store.Run{
		run(1, store.StatusSkipped, at, 0), run(2, store.StatusSuccess, at.Add(time.Second), time.Second),
		run(3, store.StatusTimeout, at.Add(5*time.Hour), time.Second), run(4, store.StatusFailed, at.Add(5*time.Hour+time.Second), time.Second),
	}, from, to)
	if len(bins) != 2 || bins[0].Status != "success" || bins[0].Runs != 2 || bins[1].Status != "failed" || bins[1].Failed != 2 || bins[1].RunID != 4 {
		t.Errorf("bins = %+v %+v", bins[0], bins[len(bins)-1])
	}
	// A run that started before the span goes in the first slice.
	if bins := binRuns([]*store.Run{run(1, store.StatusSuccess, from.Add(-time.Hour), 2*time.Hour)}, from, to); len(bins) != 1 || bins[0].From != formatTime(from.Add(-time.Hour)) {
		t.Errorf("run before the span: %+v", bins)
	}
}
