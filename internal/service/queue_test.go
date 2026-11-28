package service

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

func TestListQueue(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	ctx := context.Background()
	s, _ := newTestService(t, time.Now().Round(0))
	s.catalog.OnChange(s.sched.Wake)
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- s.sched.Run(runCtx) }()
	t.Cleanup(func() { stop(); <-done })
	if _, err := s.CreateGroup(ctx, &genjobs.CreateGroupPayload{Name: "api", MaxConcurrent: 1}); err != nil {
		t.Fatal(err)
	}

	// a takes the slot of api until released; b waits for it, d behind b
	// (api is strict), and c for a group that is not defined.
	gate := t.TempDir()
	spec := func(name, cmd string, groups ...string) *genjobs.JobSpec {
		sp := onceSpec(t, "daily 09:00")
		sp.Name, sp.Command, sp.Groups, sp.Workdir = name, ptr(cmd), groups, gate
		return sp
	}
	for _, sp := range []*genjobs.JobSpec{
		spec("a", "while [ ! -f go ]; do sleep 0.02; done", "api"),
		withMaxWait(spec("b", "true", "api"), "20m"),
		spec("c", "true", "nope"),
		withTags(spec("d", "true", "api"), "x"),
	} {
		if _, err := s.Create(ctx, sp); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { os.WriteFile(filepath.Join(gate, "go"), nil, 0o600) })
	for _, name := range []string{"a", "b", "c", "d"} {
		if _, err := s.Run(ctx, &genjobs.RunPayload{Name: name}); err != nil {
			t.Fatalf("run %s: %v", name, err)
		}
	}

	var q *genjobs.Queue
	// The scheduler looks at the queue after the runs are recorded.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var err error
		if q, err = s.ListQueue(ctx, nil); err != nil {
			t.Fatal(err)
		}
		if len(q.Queued) == 2 && len(q.Blocked) == 1 && q.Queued[1].Wait != nil && q.Blocked[0].Wait != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue = %+v, blocked %+v", q.Queued, q.Blocked)
		}
		time.Sleep(20 * time.Millisecond)
	}
	type entry struct {
		pos       int
		job, kind string
		holds     bool
	}
	var got []entry
	for _, r := range q.Queued {
		got = append(got, entry{r.Position, r.Job, r.Wait.Kind, r.HoldsBack})
	}
	// c waits for a group that is not defined: it is apart, with no place.
	want := []entry{{1, "b", "slots", true}, {2, "d", "behind", false}}
	if !slices.Equal(got, want) {
		t.Errorf("queued = %+v, want %+v", got, want)
	}
	b := q.Queued[0]
	if b.Wait.Group == nil || *b.Wait.Group != "api" || b.Wait.Used == nil || *b.Wait.Used != 1 || b.Wait.Max == nil || *b.Wait.Max != 1 {
		t.Errorf("wait of b = %+v", b.Wait)
	}
	if b.Reason == nil || *b.Reason != "group api: 1 of 1 slots in use" || b.Trigger != "manual" || b.Weight != 1 || !slices.Equal(b.Groups, []string{"api"}) {
		t.Errorf("b = %+v", b)
	}
	// b is skipped at its max_wait; c has no deadline.
	if b.Deadline == nil || b.OnDeadline == nil || *b.OnDeadline != "skip" {
		t.Errorf("deadline of b = %v, %v", b.Deadline, b.OnDeadline)
	}
	if d := q.Queued[1]; d.Deadline != nil || d.OnDeadline != nil {
		t.Errorf("deadline of d = %v, %v", d.Deadline, d.OnDeadline)
	}
	if c := q.Blocked[0]; c.Job != "c" || c.Position != 0 || c.Wait.Kind != "undefined" || c.Wait.Group == nil || *c.Wait.Group != "nope" {
		t.Errorf("blocked = %+v, wait %+v", c, c.Wait)
	}

	// The status tells of the run that cannot start, and counts every run
	// that waits.
	st, err := s.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.QueuedRuns != 3 || len(st.Blocked) != 1 || st.Blocked[0].Job != "c" || st.Blocked[0].Wait.Kind != "undefined" || st.Blocked[0].Reason != "group nope is not defined" {
		t.Errorf("status = queued_runs %d, blocked %+v", st.QueuedRuns, st.Blocked)
	}
	// The job is blocked, and warned of; it is told of once, as an event.
	cj, err := s.Get(ctx, &genjobs.GetPayload{Name: "c", Runs: 1})
	if err != nil {
		t.Fatal(err)
	}
	if cj.Job.State != stateBlocked || len(cj.Job.Warnings) != 1 {
		t.Errorf("c = state %s, warnings %v", cj.Job.State, cj.Job.Warnings)
	}
	s.sched.Wake()
	time.Sleep(100 * time.Millisecond) // another look at the queue tells nothing new
	evs, err := s.ListEvents(ctx, &genjobs.ListEventsPayload{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var told int
	for _, e := range evs.Events {
		if e.Kind == "blocked" && e.Job == "c" {
			told++
		}
	}
	if told != 1 {
		t.Errorf("blocked events of c = %d, want 1 (%+v)", told, evs.Events)
	}

	if len(q.Running) != 1 {
		t.Fatalf("running = %+v", q.Running)
	}
	a := q.Running[0]
	if a.Job != "a" || a.RunID == nil || a.TimeoutAt == nil || a.Weight != 1 || !slices.Equal(a.Groups, []string{"api"}) {
		t.Errorf("running = %+v", a)
	}
	if len(q.Groups) != 1 || q.Groups[0].InUse != 1 || !slices.Equal(q.Groups[0].Waiting, []string{"b", "d"}) {
		t.Errorf("groups = %+v", q.Groups)
	}
	if !slices.Equal(q.Undefined, []string{"nope"}) {
		t.Errorf("undefined = %v", q.Undefined)
	}

	// Filtered, it lists the runs of the jobs that match, at their places in
	// the whole queue, and their groups.
	type view struct {
		queued, blocked, running, groups, undefined []string
	}
	viewOf := func(p *genjobs.ListQueuePayload) view {
		t.Helper()
		q, err := s.ListQueue(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		v := view{[]string{}, []string{}, []string{}, []string{}, q.Undefined}
		for _, r := range q.Queued {
			v.queued = append(v.queued, fmt.Sprintf("%d:%s", r.Position, r.Job))
		}
		for _, r := range q.Blocked {
			v.blocked = append(v.blocked, r.Job)
		}
		for _, r := range q.Running {
			v.running = append(v.running, r.Job)
		}
		for _, g := range q.Groups {
			v.groups = append(v.groups, fmt.Sprintf("%s:%d", g.Name, g.InUse))
		}
		return v
	}
	for _, tc := range []struct {
		p    *genjobs.ListQueuePayload
		want view
	}{
		{&genjobs.ListQueuePayload{Group: ptr("api")}, view{[]string{"1:b", "2:d"}, []string{}, []string{"a"}, []string{"api:1"}, []string{}}},
		{&genjobs.ListQueuePayload{Group: ptr("nope")}, view{[]string{}, []string{"c"}, []string{}, []string{}, []string{"nope"}}},
		// d is second in the queue; a, which it waits for, is not listed, but
		// the slot it takes is counted.
		{&genjobs.ListQueuePayload{Tag: []string{"x"}}, view{[]string{"2:d"}, []string{}, []string{}, []string{"api:1"}, []string{}}},
		{&genjobs.ListQueuePayload{Tag: []string{"x", "y"}}, view{[]string{}, []string{}, []string{}, []string{}, []string{}}},
	} {
		got := viewOf(tc.p)
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("list_queue tag %v group %v = %+v, want %+v", tc.p.Tag, tc.p.Group, got, tc.want)
		}
	}

	// The job tells the same, in fields.
	job, err := s.Get(ctx, &genjobs.GetPayload{Name: "b", Runs: 1})
	if err != nil {
		t.Fatal(err)
	}
	if w := job.Job.QueueWait; w == nil || w.Kind != "slots" || w.Group == nil || *w.Group != "api" {
		t.Errorf("queue_wait of b = %+v", w)
	}
	job, err = s.Get(ctx, &genjobs.GetPayload{Name: "a", Runs: 1})
	if err != nil {
		t.Fatal(err)
	}
	if job.Job.QueueWait != nil {
		t.Errorf("queue_wait of a running job = %+v", job.Job.QueueWait)
	}
}

func withTags(sp *genjobs.JobSpec, tags ...string) *genjobs.JobSpec {
	sp.Tags = tags
	return sp
}

func withMaxWait(sp *genjobs.JobSpec, d string) *genjobs.JobSpec {
	sp.MaxWait = &d
	return sp
}

// TestWaitingStates checks the state of jobs whose run waits: queued,
// overdue for a within job past its deadline, and blocked for one that
// cannot start, before overdue.
func TestWaitingStates(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	ctx := context.Background()
	now := time.Now().Round(0)
	s, st := newTestService(t, now)
	s.catalog.OnChange(s.sched.Wake)
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- s.sched.Run(runCtx) }()
	t.Cleanup(func() { stop(); <-done })
	if _, err := s.CreateGroup(ctx, &genjobs.CreateGroupPayload{Name: "api", MaxConcurrent: 1}); err != nil {
		t.Fatal(err)
	}
	gate := t.TempDir()
	t.Cleanup(func() { os.WriteFile(filepath.Join(gate, "go"), nil, 0o600) })
	spec := func(name, sched, cmd string, groups ...string) *genjobs.JobSpec {
		sp := onceSpec(t, sched)
		sp.Name, sp.Command, sp.Groups, sp.Workdir = name, ptr(cmd), groups, gate
		return sp
	}
	// hold takes the slot of api first: a within job runs at once when it is
	// made, and then waits behind it.
	if _, err := s.Create(ctx, spec("hold", "daily 09:00", "while [ ! -f go ]; do sleep 0.02; done", "api")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(ctx, &genjobs.RunPayload{Name: "hold"}); err != nil {
		t.Fatal(err)
	}
	for _, sp := range []*genjobs.JobSpec{
		spec("late", "within 1h", "true", "api"),   // last succeeded 2 hours ago
		spec("fresh", "within 1h", "true", "api"),  // succeeded just now
		spec("stuck", "within 1h", "true", "nope"), // past its deadline too, in a group not defined
	} {
		if _, err := s.Create(ctx, sp); err != nil {
			t.Fatal(err)
		}
	}
	// Their runs wait in the queue before the past runs are written: a run
	// written first would plan the next one an hour later.
	deadline := time.Now().Add(5 * time.Second)
	for _, name := range []string{"late", "fresh", "stuck"} {
		for {
			if _, ok := s.sched.Queued(mustJob(t, st, name).ID); ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no run of %s is queued", name)
			}
			s.sched.Wake()
			time.Sleep(20 * time.Millisecond)
		}
	}
	succeeded := func(name string, at time.Time) {
		if err := st.CreateRun(ctx, &store.Run{JobID: mustJob(t, st, name).ID, Trigger: store.TriggerSchedule,
			Status: store.StatusSuccess, StartedAt: at, FinishedAt: &at}); err != nil {
			t.Fatal(err)
		}
	}
	succeeded("late", now.Add(-2*time.Hour))
	succeeded("fresh", now)
	succeeded("stuck", now.Add(-2*time.Hour))
	want := map[string]string{"hold": stateRunning, "late": stateOverdue, "fresh": stateQueued, "stuck": stateBlocked}
	deadline = time.Now().Add(5 * time.Second)
	for {
		got := map[string]string{}
		for name := range want {
			g, err := s.Get(ctx, &genjobs.GetPayload{Name: name, Runs: 1})
			if err != nil {
				t.Fatal(err)
			}
			got[name] = g.Job.State
		}
		if maps.Equal(got, want) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("states = %v, want %v", got, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
	list, err := s.List(ctx, &genjobs.ListPayload{Sort: "state"})
	if err != nil {
		t.Fatal(err)
	}
	if c := list.Counts; c.Blocked != 1 || c.Overdue != 1 || c.Queued != 1 || c.Running != 1 {
		t.Errorf("counts = %+v", c)
	}
	// The ones to see to come first: blocked, then overdue.
	if len(list.Jobs) < 2 || list.Jobs[0].Name != "stuck" || list.Jobs[1].Name != "late" {
		var names []string
		for _, j := range list.Jobs {
			names = append(names, j.Name+":"+j.State)
		}
		t.Errorf("order = %v", names)
	}
}
