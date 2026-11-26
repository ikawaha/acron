package service

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// fixture makes jobs in each state. now is 2026-11-26 12:00.
func fixture(t *testing.T) *Service {
	t.Helper()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	s, st := newTestService(t, now)
	ctx := context.Background()
	add := func(name, expr string, paused bool, runs ...string) {
		t.Helper()
		spec := onceSpec(t, expr)
		spec.Name, spec.Paused = name, paused
		if _, err := s.Create(ctx, spec); err != nil {
			t.Fatal(err)
		}
		j, _ := st.GetJobByName(ctx, name)
		for i, status := range runs {
			at := now.Add(time.Duration(-len(runs)+i) * time.Hour)
			if name == "b-ok" {
				at = at.Add(-30 * time.Minute) // older than the other latest runs
			}
			r := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: status, StartedAt: at, FinishedAt: &at}
			if err := st.CreateRun(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	add("a-idle", "0 13 * * *", false)                                              // next 13:00
	add("b-ok", "0 15 * * *", false, store.StatusSuccess)                           // next 15:00, last 11:30
	add("c-failing", "0 14 * * *", false, store.StatusFailed)                       // next 14:00, last 11:00
	add("d-paused", "0 9 * * *", true, store.StatusFailed)                          // no next, last 11:00
	add("e-failing", "0 18 * * *", false, store.StatusSuccess, store.StatusTimeout) // last 11:00
	// A once job that ran: its time is moved to the past after it is created.
	add("f-done", "@once 2026-11-26T13:00", false)
	j, _ := st.GetJobByName(ctx, "f-done")
	f, err := st.IndexedFileOf(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	j.Schedule = schedule.MustParse("@once 2026-11-26T11:00")
	if err := st.IndexJob(ctx, j, f.File); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobState(ctx, j.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-time.Hour)
	if err := st.CreateRun(ctx, &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusSuccess, StartedAt: at, FinishedAt: &at}); err != nil {
		t.Fatal(err)
	}
	return s
}

func names(jobs []*genjobs.Job) []string {
	var res []string
	for _, j := range jobs {
		res = append(res, j.Name)
	}
	return res
}

func TestListSort(t *testing.T) {
	s := fixture(t)
	desc, asc := "desc", "asc"
	tests := []struct {
		sort  string
		order *string
		want  []string
	}{
		{"state", nil, []string{"c-failing", "e-failing", "b-ok", "a-idle", "d-paused", "f-done"}},
		{"state", &desc, []string{"f-done", "d-paused", "a-idle", "b-ok", "c-failing", "e-failing"}},
		{"name", nil, []string{"a-idle", "b-ok", "c-failing", "d-paused", "e-failing", "f-done"}},
		{"name", &desc, []string{"f-done", "e-failing", "d-paused", "c-failing", "b-ok", "a-idle"}},
		// Jobs with no next run come last, in both orders.
		{"next_run", nil, []string{"a-idle", "c-failing", "b-ok", "e-failing", "d-paused", "f-done"}},
		{"next_run", &desc, []string{"e-failing", "b-ok", "c-failing", "a-idle", "d-paused", "f-done"}},
		// Latest first by default; jobs that never ran come last.
		{"last_run", nil, []string{"c-failing", "d-paused", "e-failing", "f-done", "b-ok", "a-idle"}},
		{"last_run", &asc, []string{"b-ok", "c-failing", "d-paused", "e-failing", "f-done", "a-idle"}},
	}
	for _, tt := range tests {
		name := tt.sort
		if tt.order != nil {
			name += " " + *tt.order
		}
		t.Run(name, func(t *testing.T) {
			res, err := s.List(context.Background(), &genjobs.ListPayload{Sort: tt.sort, Order: tt.order})
			if err != nil {
				t.Fatal(err)
			}
			if got := names(res.Jobs); !slices.Equal(got, tt.want) {
				t.Errorf("got %v\nwant %v", got, tt.want)
			}
		})
	}
}

func TestListFilterAndPages(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()

	res, err := s.List(ctx, &genjobs.ListPayload{Sort: "name", State: []string{"failing", "done"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := names(res.Jobs), []string{"c-failing", "e-failing", "f-done"}; !slices.Equal(got, want) || res.Total != 3 {
		t.Errorf("filtered: %v (total %d), want %v (total 3)", got, res.Total, want)
	}
	// The counts are of all jobs, not only the filtered ones.
	c := res.Counts
	if got := fmt.Sprint(c.Failing, c.Running, c.OK, c.Idle, c.Paused, c.Done); got != "2 0 1 1 1 1" {
		t.Errorf("counts (failing running ok idle paused done) = %s", got)
	}

	var pages [][]string
	for offset := 0; offset < 6; offset += 4 {
		res, err := s.List(ctx, &genjobs.ListPayload{Sort: "name", Limit: ptr(4), Offset: offset})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 6 {
			t.Errorf("total = %d, want 6", res.Total)
		}
		pages = append(pages, names(res.Jobs))
	}
	if want := [][]string{{"a-idle", "b-ok", "c-failing", "d-paused"}, {"e-failing", "f-done"}}; fmt.Sprint(pages) != fmt.Sprint(want) {
		t.Errorf("pages = %v, want %v", pages, want)
	}
	if res, _ := s.List(ctx, &genjobs.ListPayload{Sort: "name", Offset: 100}); len(res.Jobs) != 0 || res.Total != 6 {
		t.Errorf("past the end: %d jobs, total %d", len(res.Jobs), res.Total)
	}
}

func TestListDefaultLimit(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	s, _ := newTestService(t, now)
	ctx := context.Background()
	for i := range defaultMCPLimit + 5 {
		spec := onceSpec(t, "@hourly")
		spec.Name = fmt.Sprintf("job%02d", i)
		if _, err := s.Create(ctx, spec); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name string
		ctx  context.Context
		want int
	}{
		{"REST", ctx, defaultMCPLimit + 5},
		{"MCP", WithMCP(ctx), defaultMCPLimit},
	} {
		res, err := s.List(tt.ctx, &genjobs.ListPayload{Sort: "name"})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Jobs) != tt.want || res.Total != defaultMCPLimit+5 {
			t.Errorf("%s: %d jobs (total %d), want %d", tt.name, len(res.Jobs), res.Total, tt.want)
		}
	}
}
