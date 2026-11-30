package store

import (
	"context"
	"testing"
	"time"
)

func TestItems(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	status := func() map[string]string {
		t.Helper()
		m, err := st.SeenItems(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for k, it := range m {
			out[k] = it.Status
		}
		return out
	}
	// a fails three times and is dead; b fails, then is done.
	for i := 0; i < 3; i++ {
		if err := st.MarkItems(ctx, j.ID, int64(i+1), []string{"a"}, false, 3); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.MarkItems(ctx, j.ID, 4, []string{"b"}, false, 3); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkItems(ctx, j.ID, 5, []string{"b"}, true, 3); err != nil {
		t.Fatal(err)
	}
	if got := status(); got["a"] != ItemDead || got["b"] != ItemDone {
		t.Errorf("items %v", got)
	}
	// A done item that fails in a rerun stays done.
	if err := st.MarkItems(ctx, j.ID, 6, []string{"b"}, false, 3); err != nil {
		t.Fatal(err)
	}
	if got := status(); got["b"] != ItemDone {
		t.Errorf("b after a failure: %v", got)
	}
	if n, err := st.ResetItems(ctx, j.ID, nil, ItemDead); err != nil || n != 1 || status()["a"] != "" {
		t.Errorf("reset dead: %d, %v, %v", n, err, status())
	}
	if _, err := st.ResetItems(ctx, j.ID, nil, "lost"); err != ErrNoStatus {
		t.Errorf("reset a bad status: %v", err)
	}
	if err := st.ForgetDone(ctx, j.ID, time.Now().Add(time.Hour)); err != nil || len(status()) != 0 {
		t.Errorf("forget done: %v, %v", err, status())
	}
}

// Runs that found nothing to do are kept apart, like skipped ones, and do
// not tell the state of the job.
func TestNoItemsRuns(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	ok := &Run{JobID: j.ID, Trigger: TriggerSchedule, Status: StatusSuccess, StartedAt: time.Unix(100, 0)}
	if err := st.CreateRun(ctx, ok); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < KeepSkipped+5; i++ {
		if err := st.CreateRun(ctx, &Run{JobID: j.ID, Trigger: TriggerSchedule, Status: StatusNoItems, StartedAt: time.Unix(int64(200+i), 0)}); err != nil {
			t.Fatal(err)
		}
	}
	if last, err := st.LastRun(ctx, j.ID); err != nil || last.ID != ok.ID {
		t.Errorf("last run: %+v, %v", last, err)
	}
	if _, err := st.PruneRuns(ctx, j.ID, 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	runs, _ := st.ListRuns(ctx, j.ID, 100)
	if len(runs) != KeepSkipped+1 {
		t.Errorf("%d runs kept, want %d no_items and the success", len(runs), KeepSkipped)
	}
}

func TestUsage(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	now := time.Date(2026, 11, 27, 12, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		ago  time.Duration
		n    int
		cost float64
	}{{time.Hour, 1, 0.5}, {time.Hour, 3, 0.25}, {2 * 24 * time.Hour, 2, 1}, {9 * 24 * time.Hour, 5, 9}} {
		if err := st.AddUsage(ctx, j.ID, now.Add(-c.ago), c.n, c.cost); err != nil {
			t.Fatal(err)
		}
	}
	u, err := st.Usages(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := u[j.ID]; got != (Usage{Runs24h: 4, Runs7d: 6, Cost24h: 0.75, Cost7d: 1.75}) {
		t.Errorf("usage %+v", got)
	}
}
