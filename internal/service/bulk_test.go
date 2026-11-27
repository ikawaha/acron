package service

import (
	"context"
	"runtime"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

func TestBulk(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	s, st := newTestService(t, now)
	create := func(name, sched string, tags ...string) {
		t.Helper()
		spec := onceSpec(t, sched)
		spec.Name, spec.Tags = name, tags
		if _, err := s.Create(ctx, spec); err != nil {
			t.Fatal(err)
		}
	}
	create("a", "daily 09:00", "x")
	create("b", "daily 09:00", "x", "y")
	create("c", "daily 09:00", "y")
	create("o", "@once 2026-11-26T13:00", "x")

	results := func(r *genjobs.BulkResult) map[string]string {
		m := map[string]string{}
		for _, it := range r.Jobs {
			m[it.Name] = it.Result
			if it.Error != nil {
				m[it.Name] += ": " + *it.Error
			}
		}
		return m
	}
	enabled := func(name string) bool {
		t.Helper()
		j, err := st.GetJobByName(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return j.Enabled
	}

	// No condition: refused.
	if _, err := s.PauseJobs(ctx, &genjobs.PauseJobsPayload{}); !isBadRequest(err) {
		t.Errorf("no condition: err = %v, want bad_request", err)
	}
	if _, err := s.ResumeJobs(ctx, &genjobs.JobSelector{Names: []string{}}); !isBadRequest(err) {
		t.Errorf("empty names: err = %v, want bad_request", err)
	}

	// By tag: the jobs with all the tags.
	r, err := s.PauseJobs(ctx, &genjobs.PauseJobsPayload{Tag: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := results(r); len(got) != 3 || got["a"] != "paused" || got["b"] != "paused" || got["o"] != "paused" {
		t.Errorf("pause tag x: %v", got)
	}
	if enabled("a") || enabled("b") || !enabled("c") || r.Jobs[0].Job.Enabled {
		t.Errorf("after pause: a=%v b=%v c=%v", enabled("a"), enabled("b"), enabled("c"))
	}
	r, _ = s.PauseJobs(ctx, &genjobs.PauseJobsPayload{Tag: []string{"x", "y"}})
	if got := results(r); len(got) != 1 || got["b"] != "unchanged" {
		t.Errorf("pause tags x and y again: %v", got)
	}

	// By names, with one no job has.
	r, _ = s.PauseJobs(ctx, &genjobs.PauseJobsPayload{Names: []string{"c", "nope"}})
	if got := results(r); got["c"] != "paused" || got["nope"] != `failed: no job named "nope"` {
		t.Errorf("pause names: %v", got)
	}

	// Resume, once the time of the once job passed: it fails, the others go on.
	s.now = func() time.Time { return now.Add(2 * time.Hour) }
	r, err = s.ResumeJobs(ctx, &genjobs.JobSelector{State: []string{stateIdle, statePaused}, Tag: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	got := results(r)
	if got["a"] != "resumed" || got["b"] != "resumed" || got["o"][:7] != "failed:" {
		t.Errorf("resume: %v", got)
	}
	if !enabled("a") || enabled("o") || enabled("c") {
		t.Errorf("after resume: a=%v o=%v c=%v", enabled("a"), enabled("o"), enabled("c"))
	}

	// All.
	r, _ = s.ResumeJobs(ctx, &genjobs.JobSelector{All: true})
	if got := results(r); len(got) != 4 || got["c"] != "resumed" || got["a"] != "unchanged" {
		t.Errorf("resume all: %v", got)
	}
}

func TestPauseStopRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	ctx := context.Background()
	s, st := newTestService(t, time.Now())
	for _, name := range []string{"stoppable", "keep"} {
		spec := onceSpec(t, "daily 09:00")
		spec.Name = name
		spec.Command = ptr("while :; do sleep 0.05; done")
		spec.Interruptible = ptr(name == "stoppable")
		spec.StopGrace = ptr("1s")
		if _, err := s.Create(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Run(ctx, &genjobs.RunPayload{Name: name, Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { s.Cancel(ctx, &genjobs.CancelPayload{Name: "keep"}); s.sched.Check(ctx) })

	r, err := s.PauseJobs(ctx, &genjobs.PauseJobsPayload{Names: []string{"stoppable", "keep"}, StopRunning: true})
	if err != nil {
		t.Fatal(err)
	}
	runs := map[string]string{}
	for _, it := range r.Jobs {
		if it.Run != nil {
			runs[it.Name] = *it.Run
		}
	}
	if runs["stoppable"] != "stopped" || runs["keep"] != "running" {
		t.Errorf("runs = %v", runs)
	}
	j, _ := st.GetJobByName(ctx, "stoppable")
	deadline := time.Now().Add(5 * time.Second)
	for s.sched.IsRunning(j.ID) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	runList, _ := st.ListRuns(ctx, j.ID, 1)
	if len(runList) != 1 || runList[0].Status != "stopped" || runList[0].Error != "stopped by a pause of the job" {
		t.Errorf("run of stoppable = %+v", runList)
	}
	k, _ := st.GetJobByName(ctx, "keep")
	if !s.sched.IsRunning(k.ID) {
		t.Error("the run of keep stopped")
	}

	// A single pause without stop_running lets an interruptible run go on.
	spec := onceSpec(t, "daily 09:00")
	spec.Name, spec.Command, spec.Interruptible = "single", ptr("while :; do sleep 0.05; done"), ptr(true)
	if _, err := s.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(ctx, &genjobs.RunPayload{Name: "single", Force: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Cancel(ctx, &genjobs.CancelPayload{Name: "single"}) })
	got, err := s.Pause(ctx, &genjobs.PausePayload{Name: "single"})
	if err != nil {
		t.Fatal(err)
	}
	sj, _ := st.GetJobByName(ctx, "single")
	if got.Enabled || !s.sched.IsRunning(sj.ID) {
		t.Errorf("single: enabled=%v running=%v", got.Enabled, s.sched.IsRunning(sj.ID))
	}
	if _, err := s.Pause(ctx, &genjobs.PausePayload{Name: "single", StopRunning: true}); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for s.sched.IsRunning(sj.ID) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if s.sched.IsRunning(sj.ID) {
		t.Error("single: pause with stop_running did not stop the run")
	}
}

// A run stopped on purpose leaves the state of the job as the run before
// made it, and shows as the latest run.
func TestStoppedRunKeepsState(t *testing.T) {
	ctx := context.Background()
	s, st := newTestService(t, time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local))
	spec := onceSpec(t, "daily 09:00")
	spec.Name = "j"
	if _, err := s.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	j, _ := st.GetJobByName(ctx, "j")
	add := func(status string) {
		t.Helper()
		if err := st.CreateRun(ctx, &store.Run{JobID: j.ID, Trigger: store.TriggerManual, Status: status, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		got, err := s.Get(ctx, &genjobs.GetPayload{Name: "j", Runs: 5})
		if err != nil {
			t.Fatal(err)
		}
		list, _ := s.List(ctx, &genjobs.ListPayload{Sort: "name"})
		if got.Job.State != want || got.Job.LastRun.Status != store.StatusStopped || list.Jobs[0].State != want {
			t.Errorf("state = %s (list %s), last run %s; want %s, stopped", got.Job.State, list.Jobs[0].State, got.Job.LastRun.Status, want)
		}
	}
	add(store.StatusStopped)
	check(stateIdle) // nothing tells yet
	add(store.StatusSuccess)
	add(store.StatusStopped)
	check(stateOK)
	add(store.StatusFailed)
	add(store.StatusStopped)
	check(stateFailing)
}
