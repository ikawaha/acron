package service

import (
	"context"
	"strings"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

func TestCapacityWarnings(t *testing.T) {
	ctx := context.Background()
	s, st := newTestService(t, time.Now())
	if _, err := s.CreateGroup(ctx, &genjobs.CreateGroupPayload{Name: "api", MaxConcurrent: 1}); err != nil {
		t.Fatal(err)
	}
	create := func(name, sched string) int64 {
		t.Helper()
		sp := onceSpec(t, "daily 09:00")
		sp.Name, sp.Schedule, sp.Groups = name, apiSchedule(sched), []string{"api"}
		if _, err := s.Create(ctx, sp); err != nil {
			t.Fatal(err)
		}
		return mustJob(t, st, name).ID
	}
	succeed := func(id int64, took time.Duration) {
		t.Helper()
		for i := range 3 {
			start := time.Now().Add(-time.Duration(i+2) * time.Hour)
			end := start.Add(took)
			if err := st.CreateRun(ctx, &store.Run{JobID: id, Trigger: store.TriggerSchedule, Status: store.StatusSuccess, StartedAt: start, FinishedAt: &end}); err != nil {
				t.Fatal(err)
			}
		}
	}
	capacity := func(name string) bool {
		t.Helper()
		d, err := s.Get(ctx, &genjobs.GetPayload{Name: name, Runs: 1})
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range d.Job.Warnings {
			if strings.Contains(w, "slots in an hour") || strings.Contains(w, "1 時間に slot") {
				return true
			}
		}
		return false
	}
	// Hourly, 50 minutes; within 30m, 10 minutes, so twice an hour: 70m of 60m.
	succeed(create("hourly", "0 * * * *"), 50*time.Minute)
	w := create("within", "within 30m")
	if capacity("within") {
		t.Error("warned before the within job ran")
	}
	succeed(w, 10*time.Minute)
	if !capacity("within") {
		t.Error("70m of 60m: no warning")
	}
	if capacity("hourly") {
		t.Error("a job without a deadline is warned")
	}
	// Two slots are enough.
	if _, err := s.UpdateGroup(ctx, &genjobs.UpdateGroupPayload{Name: "api", MaxConcurrent: ptr(2)}); err != nil {
		t.Fatal(err)
	}
	if capacity("within") {
		t.Error("70m of 120m: warned")
	}
}
