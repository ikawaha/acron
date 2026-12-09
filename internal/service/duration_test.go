package service

import (
	"context"
	"reflect"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

func TestEstimate(t *testing.T) {
	sec := func(v ...int) []time.Duration {
		var ds []time.Duration
		for _, s := range v {
			ds = append(ds, time.Duration(s)*time.Second)
		}
		return ds
	}
	for _, c := range []struct {
		ds          []time.Duration
		median, p90 int
	}{
		{sec(30, 10, 20), 20, 30},
		{sec(10, 20, 30, 40), 25, 40},
		{sec(1, 2, 3, 4, 5, 6, 7, 8, 9, 100), 5, 9},                               // one long run is above the p90
		{sec(5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 60, 60), 5, 5}, // the 18th of 20
		{sec(5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 60, 60, 60), 5, 60},
	} {
		got := toDuration(store.EstimateDurations(c.ds))
		if got.MedianSeconds != c.median || got.P90Seconds != c.p90 || got.Runs != len(c.ds) || got.Tentative != (len(c.ds) < 10) {
			t.Errorf("estimate(%v) = %+v, want median %d, p90 %d", c.ds, got, c.median, c.p90)
		}
	}
}

func TestDuration(t *testing.T) {
	ctx := context.Background()
	s, st := newTestService(t, time.Now())
	sp := onceSpec(t, "daily 09:00")
	sp.Name = "a"
	if _, err := s.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	id := mustJob(t, st, "a").ID
	add := func(status string, took time.Duration) {
		t.Helper()
		start := time.Now().Add(-time.Hour)
		end := start.Add(took)
		if err := st.CreateRun(ctx, &store.Run{JobID: id, Trigger: store.TriggerSchedule, Status: status, StartedAt: start, FinishedAt: &end}); err != nil {
			t.Fatal(err)
		}
	}
	// The job tells it too, in get_job and list_jobs.
	get := func() *genjobs.JobDuration {
		t.Helper()
		d, err := s.Get(ctx, &genjobs.GetPayload{Name: "a", Runs: 5})
		if err != nil {
			t.Fatal(err)
		}
		list, err := s.List(ctx, &genjobs.ListPayload{Sort: "name"})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(d.Job.Duration, d.Duration) || !reflect.DeepEqual(list.Jobs[0].Duration, d.Duration) {
			t.Errorf("get_job %+v, its job %+v, list_jobs %+v", d.Duration, d.Job.Duration, list.Jobs[0].Duration)
		}
		return d.Duration
	}
	// None until a run succeeded: failures do not count.
	add(store.StatusFailed, time.Hour)
	add(store.StatusTimeout, 2*time.Hour)
	if d := get(); d != nil {
		t.Errorf("with no success: %+v", d)
	}
	// Tentative from the first success.
	add(store.StatusSuccess, time.Minute)
	if d := get(); d == nil || d.MedianSeconds != 60 || d.Runs != 1 || !d.Tentative {
		t.Errorf("with 1 success: %+v", d)
	}
	add(store.StatusSuccess, 2*time.Minute)
	add(store.StatusSuccess, 3*time.Minute)
	if d := get(); d == nil || d.MedianSeconds != 120 || d.P90Seconds != 180 || d.Runs != 3 || !d.Tentative {
		t.Errorf("with 3 successes: %+v", d)
	}
	// Firm from the 10th; only the latest 20 successes count.
	for range 7 {
		add(store.StatusSuccess, 10*time.Second)
	}
	if d := get(); d == nil || d.Runs != 10 || d.Tentative {
		t.Errorf("with 10 successes: %+v", d)
	}
	for range 18 {
		add(store.StatusSuccess, 10*time.Second)
	}
	if d := get(); d == nil || d.MedianSeconds != 10 || d.P90Seconds != 10 || d.Runs != 20 || d.Tentative {
		t.Errorf("after 18 more: %+v", d)
	}
}

func TestDurationNote(t *testing.T) {
	ctx := context.Background()
	s, st := newTestService(t, time.Now())
	sp := onceSpec(t, "daily 09:00")
	sp.Name = "a"
	if _, err := s.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	id := mustJob(t, st, "a").ID
	add := func(status string, took time.Duration) int64 {
		t.Helper()
		start := time.Now().Add(-time.Hour)
		end := start.Add(took)
		r := &store.Run{JobID: id, Trigger: store.TriggerSchedule, Status: status, StartedAt: start, FinishedAt: &end}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	notes := func() map[int64]string {
		t.Helper()
		res, err := s.ListRuns(ctx, &genjobs.ListRunsPayload{Name: "a", Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.Get(ctx, &genjobs.GetPayload{Name: "a", Runs: 100})
		if err != nil {
			t.Fatal(err)
		}
		m := map[int64]string{}
		for i, r := range res.Runs {
			if r.DurationNote != nil {
				m[r.ID] = *r.DurationNote
			}
			if (r.DurationNote == nil) != (d.Runs[i].DurationNote == nil) {
				t.Errorf("run %d: list_runs and get_job differ", r.ID)
			}
		}
		return m
	}
	long := add(store.StatusSuccess, 30*time.Minute)
	if n := notes(); len(n) != 0 {
		t.Errorf("by a tentative estimate: %v", n)
	}
	for range 10 {
		add(store.StatusSuccess, 2*time.Minute)
	}
	short := add(store.StatusSuccess, 5*time.Second)
	add(store.StatusFailed, 5*time.Second)  // only successes
	add(store.StatusSuccess, 7*time.Minute) // within max(4m, 7m) of p90 2m
	if n := notes(); len(n) != 2 || n[long] != "long" || n[short] != "short" {
		t.Errorf("notes = %v, want %d long and %d short", n, long, short)
	}
}
