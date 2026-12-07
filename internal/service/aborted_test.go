package service

import (
	"context"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// A run the daemon aborted (it stopped while the run ran) tells nothing of
// its job: a job that runs again takes its state from the run before; a once
// job whose time passed stays failing, its work cut off. The latest run is
// still the aborted one.
func TestStateAfterAbortedRun(t *testing.T) {
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.Local)
	s, st := newTestService(t, now)
	ctx := context.Background()
	add := func(name, expr string, statuses ...string) {
		t.Helper()
		spec := onceSpec(t, expr)
		spec.Name = name
		if _, err := s.Create(ctx, spec); err != nil {
			t.Fatal(err)
		}
		j, _ := st.GetJobByName(ctx, name)
		for i, status := range statuses {
			at := now.Add(time.Duration(i-len(statuses)) * time.Hour)
			r := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: status, StartedAt: at, FinishedAt: &at}
			if status == store.StatusAborted {
				r.Error = store.ErrorAbortedWhileRunning
			}
			if err := st.CreateRun(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	add("ok-then-aborted", "0 18 * * *", store.StatusSuccess, store.StatusAborted)
	add("failed-then-aborted", "0 18 * * *", store.StatusFailed, store.StatusAborted, store.StatusAborted)
	add("only-aborted", "0 18 * * *", store.StatusAborted)
	add("stopped-then-aborted", "0 18 * * *", store.StatusStopped, store.StatusAborted)
	// A once job whose time passed, its run aborted.
	add("once-aborted", "@once 2026-12-07T16:00")
	j, _ := st.GetJobByName(ctx, "once-aborted")
	f, err := st.IndexedFileOf(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	j.Schedule = schedule.MustParse("@once 2026-12-07T14:00")
	if err := st.IndexJob(ctx, j, f.File); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobState(ctx, j.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-time.Hour)
	if err := st.CreateRun(ctx, &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusAborted, StartedAt: at, FinishedAt: &at, Error: store.ErrorAbortedWhileRunning}); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"ok-then-aborted":      stateOK,
		"failed-then-aborted":  stateFailing,
		"only-aborted":         stateIdle,
		"stopped-then-aborted": stateStopped,
		"once-aborted":         stateFailing,
	}
	res, err := s.List(ctx, &genjobs.ListPayload{Sort: "name"})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range res.Jobs {
		if v.State != want[v.Name] {
			t.Errorf("list: %s is %s, want %s", v.Name, v.State, want[v.Name])
		}
		if v.LastRun == nil || v.LastRun.Status != store.StatusAborted {
			t.Errorf("list: %s: the latest run is %+v, want the aborted one", v.Name, v.LastRun)
		}
	}
	if res.Counts.Failing != 2 || res.Counts.OK != 1 || res.Counts.Idle != 1 {
		t.Errorf("counts: failing %d ok %d idle %d", res.Counts.Failing, res.Counts.OK, res.Counts.Idle)
	}
	// One job at a time (get, and the result of an operation) agrees.
	for name, state := range want {
		g, err := s.Get(ctx, &genjobs.GetPayload{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		if g.Job.State != state {
			t.Errorf("get: %s is %s, want %s", name, g.Job.State, state)
		}
	}

	// A failure acknowledged stays so after an aborted run, and the failure
	// before one is what is acknowledged.
	a, err := s.Acknowledge(ctx, &genjobs.AcknowledgePayload{Name: "failed-then-aborted"})
	if err != nil {
		t.Fatal(err)
	}
	fj, _ := st.GetJobByName(ctx, "failed-then-aborted")
	failed, err := st.LastSettledRun(ctx, fj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Acknowledged == nil || a.Acknowledged.RunID != failed.ID || failed.Status != store.StatusFailed {
		t.Fatalf("acknowledged %+v, want run %d (failed)", a.Acknowledged, failed.ID)
	}
	at = now
	if err := st.CreateRun(ctx, &store.Run{JobID: fj.ID, Trigger: store.TriggerSchedule, Status: store.StatusAborted, StartedAt: at, FinishedAt: &at, Error: store.ErrorAbortedWhileRunning}); err != nil {
		t.Fatal(err)
	}
	g, err := s.Get(ctx, &genjobs.GetPayload{Name: "failed-then-aborted"})
	if err != nil {
		t.Fatal(err)
	}
	if g.Job.State != stateFailing || g.Job.Acknowledged == nil {
		t.Errorf("after another aborted run: state %s, acknowledged %+v", g.Job.State, g.Job.Acknowledged)
	}
	// A job that never ran to its end has nothing to acknowledge.
	if _, err := s.Acknowledge(ctx, &genjobs.AcknowledgePayload{Name: "only-aborted"}); !isBadRequest(err) {
		t.Errorf("only aborted: err = %v, want bad_request", err)
	}
}
