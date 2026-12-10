package service

import (
	"context"
	"slices"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

func TestListToolErrors(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	s, st := newTestService(t, now)
	ids := map[string]int64{}
	for _, name := range []string{"a", "b"} {
		sp := onceSpec(t, "daily 09:00")
		sp.Name, sp.Kind, sp.Command, sp.Prompt = name, store.KindPrompt, nil, ptr("Do it.")
		if _, err := s.Create(ctx, sp); err != nil {
			t.Fatal(err)
		}
		ids[name] = mustJob(t, st, name).ID
	}
	// Runs of a 3 hours and 1 hour ago, of b 30 minutes ago, and a skipped
	// run of a, which made no call.
	run := func(job string, ago time.Duration, status string, calls int, errs ...store.ToolError) {
		t.Helper()
		at := now.Add(-ago)
		r := &store.Run{JobID: ids[job], Trigger: store.TriggerSchedule, Status: store.StatusRunning, StartedAt: at.Add(-time.Minute)}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		for i := range errs {
			errs[i].At = at
		}
		r.Status, r.FinishedAt, r.ToolCalls, r.FailedToolCalls, r.ToolErrors = status, &at, calls, len(errs), errs
		if err := st.FinishRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	ls := store.ToolError{Tool: "Bash", Call: "Bash(ls /x)", Message: "Exit code 1"}
	run("a", 3*time.Hour, store.StatusSuccess, 5, ls, store.ToolError{Tool: "Read", Call: "Read(/w/m)", Message: "File does not exist."}, ls)
	ls.Message = "Exit code 2"
	run("a", time.Hour, store.StatusFailed, 4, ls)
	run("b", 30*time.Minute, store.StatusSuccess, 2, store.ToolError{Item: "o/r#1", Tool: "mcp__e__get", Call: `mcp__e__get({"id":"x"})`, Message: "not found"})
	run("a", 10*time.Minute, store.StatusSkipped, 0)

	list := func(p *genjobs.ListToolErrorsPayload) *genjobs.ToolErrorList {
		t.Helper()
		if p.Limit == 0 {
			p.Limit = 50
		}
		res, err := s.ListToolErrors(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	calls := func(res *genjobs.ToolErrorList) []string {
		var out []string
		for _, e := range res.Errors {
			out = append(out, e.Job+" "+e.Call)
		}
		return out
	}

	all := list(&genjobs.ListToolErrorsPayload{})
	if got := calls(all); !slices.Equal(got, []string{`b mcp__e__get({"id":"x"})`, "a Bash(ls /x)", "a Bash(ls /x)", "a Read(/w/m)", "a Bash(ls /x)"}) ||
		all.Total != 5 || all.NextBefore != nil {
		t.Errorf("all: %v, total %d", got, all.Total)
	}
	if e := all.Errors[0]; e.Item == nil || *e.Item != "o/r#1" || e.Message != "not found" || e.At != formatTime(now.Add(-30*time.Minute)) {
		t.Errorf("the latest: %+v", e)
	}
	// The call that failed in the most runs comes first, with its last message.
	if len(all.Calls) != 3 {
		t.Fatalf("calls = %+v", all.Calls)
	}
	if c := all.Calls[0]; c.Job != "a" || c.Call != "Bash(ls /x)" || c.Tool != "Bash" || c.Runs != 2 || c.Count != 3 || c.LastMessage != "Exit code 2" ||
		c.LastAt != formatTime(now.Add(-time.Hour)) {
		t.Errorf("the call that failed most: %+v", c)
	}
	// The skipped run is not a run that called tools.
	if all.Runs != 3 || all.ToolCalls != 11 || all.FailedToolCalls != 5 {
		t.Errorf("totals: %d runs, %d calls, %d failed", all.Runs, all.ToolCalls, all.FailedToolCalls)
	}

	a := list(&genjobs.ListToolErrorsPayload{Job: ptr("a")})
	if a.Total != 4 || len(a.Calls) != 2 || a.Runs != 2 || a.ToolCalls != 9 || a.FailedToolCalls != 4 {
		t.Errorf("job a: total %d, %d calls counted, %d runs, %d calls, %d failed", a.Total, len(a.Calls), a.Runs, a.ToolCalls, a.FailedToolCalls)
	}
	bash := list(&genjobs.ListToolErrorsPayload{Tool: ptr("Bash")})
	if bash.Total != 3 || len(bash.Calls) != 1 {
		t.Errorf("Bash: total %d, calls %+v", bash.Total, bash.Calls)
	}
	recent := list(&genjobs.ListToolErrorsPayload{Since: ptr("2h")})
	if got := calls(recent); !slices.Equal(got, []string{`b mcp__e__get({"id":"x"})`, "a Bash(ls /x)"}) || recent.Runs != 2 || recent.ToolCalls != 6 || recent.FailedToolCalls != 2 {
		t.Errorf("since 2h: %v, %d runs, %d calls, %d failed", got, recent.Runs, recent.ToolCalls, recent.FailedToolCalls)
	}

	// In pages: the counts are of all the pages.
	p1 := list(&genjobs.ListToolErrorsPayload{Limit: 2})
	if len(p1.Errors) != 2 || p1.NextBefore == nil || *p1.NextBefore != p1.Errors[1].ID || p1.Total != 5 || len(p1.Calls) != 3 {
		t.Fatalf("first page: %v, next %v", calls(p1), p1.NextBefore)
	}
	p2 := list(&genjobs.ListToolErrorsPayload{Limit: 2, Before: p1.NextBefore})
	p3 := list(&genjobs.ListToolErrorsPayload{Limit: 2, Before: p2.NextBefore})
	if got := append(append(calls(p1), calls(p2)...), calls(p3)...); !slices.Equal(got, calls(all)) || p3.NextBefore != nil {
		t.Errorf("pages: %v, next %v", got, p3.NextBefore)
	}

	if _, err := s.ListToolErrors(ctx, &genjobs.ListToolErrorsPayload{Job: ptr("nope"), Limit: 50}); !isNotFound(err) {
		t.Errorf("unknown job: %v", err)
	}
	if _, err := s.ListToolErrors(ctx, &genjobs.ListToolErrorsPayload{Since: ptr("a day"), Limit: 50}); !isBadRequest(err) {
		t.Errorf("since a day: %v", err)
	}
}
