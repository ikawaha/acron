package store

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"
)

// AllDurations tells, for each job, what Durations tells: how long its
// latest successful runs took, newest first.
func TestAllDurations(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	a, b, none := newJob(t, st, time.Now()), newJob(t, st, time.Now()), newJob(t, st, time.Now())
	add := func(j *Job, status string, took time.Duration) {
		t.Helper()
		start := time.Now().Add(-time.Hour)
		end := start.Add(took)
		if err := st.CreateRun(ctx, &Run{JobID: j.ID, Trigger: TriggerSchedule, Status: status, StartedAt: start, FinishedAt: &end}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 4; i++ {
		add(a, StatusSuccess, time.Duration(i)*time.Minute)
		add(b, StatusFailed, time.Hour)
	}
	add(b, StatusSuccess, 7*time.Second)
	add(none, StatusFailed, time.Minute)

	all, err := st.AllDurations(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(all)); !slices.Equal(got, []int64{a.ID, b.ID}) {
		t.Errorf("jobs = %v, want %d and %d", got, a.ID, b.ID)
	}
	for _, j := range []*Job{a, b} {
		one, err := st.Durations(ctx, j.ID, 3)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(all[j.ID], one) {
			t.Errorf("job %d: %v, want %v", j.ID, all[j.ID], one)
		}
	}
	if want := []time.Duration{4 * time.Minute, 3 * time.Minute, 2 * time.Minute}; !slices.Equal(all[a.ID], want) {
		t.Errorf("job a: %v, want %v", all[a.ID], want)
	}
}
