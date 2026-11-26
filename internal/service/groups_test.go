package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
)

func isConflict(err error) bool {
	var se interface{ GoaErrorName() string }
	return err != nil && errors.As(err, &se) && se.GoaErrorName() == "conflict"
}

func TestGroups(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	ctx := context.Background()
	s, _ := newTestService(t, time.Now().Round(0))
	// The scheduler runs, as in the daemon, and hears of the changes of groups.
	s.catalog.OnChange(s.sched.Wake)
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- s.sched.Run(runCtx) }()
	t.Cleanup(func() { stop(); <-done })
	if _, err := s.CreateGroup(ctx, &genjobs.CreateGroupPayload{Name: "api", Description: ptr("example.com"), MaxConcurrent: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateGroup(ctx, &genjobs.CreateGroupPayload{Name: "api", MaxConcurrent: 1}); !isConflict(err) {
		t.Errorf("second create: err = %v, want conflict", err)
	}

	// a runs until released; b waits for its slot.
	gate := t.TempDir()
	spec := func(name, cmd string, groups ...string) *genjobs.JobSpec {
		sp := onceSpec(t, "daily 09:00")
		sp.Name, sp.Command, sp.Groups, sp.Workdir = name, ptr(cmd), groups, gate
		return sp
	}
	for _, sp := range []*genjobs.JobSpec{
		spec("a", "while [ ! -f go ]; do sleep 0.02; done", "api"),
		spec("b", "true", "api"),
		spec("c", "true", "nope"),
	} {
		if _, err := s.Create(ctx, sp); err != nil {
			t.Fatal(err)
		}
	}
	if r, err := s.Run(ctx, &genjobs.RunPayload{Name: "a"}); err != nil || r.Status == "queued" {
		t.Fatalf("run a = %+v, %v", r, err)
	}
	t.Cleanup(func() { os.WriteFile(filepath.Join(gate, "go"), nil, 0o600) })
	r, err := s.Run(ctx, &genjobs.RunPayload{Name: "b"})
	if err != nil || r.Status != "queued" || r.QueuedAt == nil {
		t.Fatalf("run b = %+v, %v", r, err)
	}
	if _, err := s.Run(ctx, &genjobs.RunPayload{Name: "b"}); !isConflict(err) {
		t.Errorf("run b again: err = %v, want conflict", err)
	}
	if _, err := s.Run(ctx, &genjobs.RunPayload{Name: "c"}); err != nil {
		t.Fatal(err)
	}

	b, err := s.Get(ctx, &genjobs.GetPayload{Name: "b", Runs: 1})
	if err != nil {
		t.Fatal(err)
	}
	if b.Job.State != stateQueued || b.Job.QueueReason == nil || *b.Job.QueueReason != "group api: 1 of 1 slots in use" {
		t.Errorf("b = state %s, reason %v", b.Job.State, b.Job.QueueReason)
	}
	list, err := s.List(ctx, &genjobs.ListPayload{Sort: "state", Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if list.Counts.Queued != 2 || list.Counts.Running != 1 {
		t.Errorf("counts = %+v", list.Counts)
	}

	groups, err := s.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups.Groups) != 1 || !slices.Equal(groups.Undefined, []string{"nope"}) {
		t.Fatalf("groups = %+v", groups)
	}
	g := groups.Groups[0]
	if g.InUse != 1 || !slices.Equal(g.Jobs, []string{"a", "b"}) || !slices.Equal(g.Waiting, []string{"b"}) || *g.Description != "example.com" {
		t.Errorf("api = %+v", g)
	}

	// A group with jobs cannot be deleted; a stale version cannot be changed.
	if err := s.DeleteGroup(ctx, &genjobs.DeleteGroupPayload{Name: "api"}); !isConflict(err) {
		t.Errorf("delete in use: err = %v, want conflict", err)
	}
	if _, err := s.UpdateGroup(ctx, &genjobs.UpdateGroupPayload{Name: "api", Version: ptr("old"), MaxConcurrent: ptr(2)}); !isConflict(err) {
		t.Errorf("update of a stale version: err = %v, want conflict", err)
	}
	// One more slot: b starts.
	got, err := s.UpdateGroup(ctx, &genjobs.UpdateGroupPayload{Name: "api", Version: &g.Version, MaxConcurrent: ptr(2)})
	if err != nil || got.MaxConcurrent != 2 {
		t.Fatalf("update = %+v, %v", got, err)
	}
	waitFor(t, "b ran", func() bool {
		d, _ := s.Get(ctx, &genjobs.GetPayload{Name: "b", Runs: 1})
		return d.Job.State == stateOK
	})

	// Canceling takes c out of the queue.
	if err := s.Cancel(ctx, &genjobs.CancelPayload{Name: "c"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, &genjobs.CancelPayload{Name: "c"}); !isConflict(err) {
		t.Errorf("cancel again: err = %v, want conflict", err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
