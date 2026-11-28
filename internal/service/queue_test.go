package service

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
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
		spec("d", "true", "api"),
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
		if q, err = s.ListQueue(ctx); err != nil {
			t.Fatal(err)
		}
		if len(q.Queued) == 3 && q.Queued[2].Wait != nil && q.Queued[1].Wait != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue = %+v", q.Queued)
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
	want := []entry{{1, "b", "slots", true}, {2, "c", "undefined", false}, {3, "d", "behind", false}}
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
	if c := q.Queued[1]; c.Deadline != nil || c.OnDeadline != nil {
		t.Errorf("deadline of c = %v, %v", c.Deadline, c.OnDeadline)
	}
	if c := q.Queued[1]; c.Wait.Group == nil || *c.Wait.Group != "nope" {
		t.Errorf("wait of c = %+v", c.Wait)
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

func withMaxWait(sp *genjobs.JobSpec, d string) *genjobs.JobSpec {
	sp.MaxWait = &d
	return sp
}
