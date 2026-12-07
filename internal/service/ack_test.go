package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

func isNotFound(err error) bool {
	var se interface{ GoaErrorName() string }
	return err != nil && errors.As(err, &se) && se.GoaErrorName() == "not_found"
}

// A failure acknowledged is not to see to: the job stays failing, but the
// list leaves it out with acknowledged=false, counts it apart and sorts it
// after the jobs to see to, until a run comes after the one acknowledged.
func TestAcknowledge(t *testing.T) {
	s := fixture(t)
	ctx := WithCaller(context.Background(), "user:alice@example.com")

	j, err := s.Acknowledge(ctx, &genjobs.AcknowledgePayload{Name: "c-failing", Note: ptr("  sent by hand  ")})
	if err != nil {
		t.Fatal(err)
	}
	a := j.Acknowledged
	if j.State != stateFailing || a == nil || a.RunID != j.LastRun.ID || a.By != "user:alice@example.com" || a.Note == nil || *a.Note != "sent by hand" || a.At != formatTime(s.now()) {
		t.Fatalf("acknowledged: state %s, %+v", j.State, a)
	}

	list := func(p *genjobs.ListPayload) (*genjobs.JobList, []string) {
		t.Helper()
		res, err := s.List(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return res, names(res.Jobs)
	}
	if _, got := list(&genjobs.ListPayload{Sort: "state"}); !slices.Equal(got, []string{"e-failing", "c-failing", "b-ok", "a-idle", "d-paused", "f-done"}) {
		t.Errorf("sort=state: %v", got)
	}
	res, got := list(&genjobs.ListPayload{Sort: "name", State: []string{"failing"}, Acknowledged: ptr(false)})
	if !slices.Equal(got, []string{"e-failing"}) || fmt.Sprint(res.Counts.Failing, res.Counts.Acknowledged) != "2 1" {
		t.Errorf("to see to: %v, counts failing %d acknowledged %d", got, res.Counts.Failing, res.Counts.Acknowledged)
	}
	if _, got := list(&genjobs.ListPayload{Sort: "name", Acknowledged: ptr(true)}); !slices.Equal(got, []string{"c-failing"}) {
		t.Errorf("acknowledged: %v", got)
	}
	tl, err := s.ListTimeline(ctx, &genjobs.ListTimelinePayload{Hours: 24})
	if err != nil {
		t.Fatal(err)
	}
	for _, tj := range tl.Jobs {
		if tj.Acknowledged != (tj.Name == "c-failing") {
			t.Errorf("timeline: %s acknowledged %v", tj.Name, tj.Acknowledged)
		}
	}

	// Only a failing job: another state, or no job, is refused.
	if _, err := s.Acknowledge(ctx, &genjobs.AcknowledgePayload{Name: "b-ok"}); !isBadRequest(err) {
		t.Errorf("ok job: err = %v, want bad_request", err)
	}
	if _, err := s.Acknowledge(ctx, &genjobs.AcknowledgePayload{Name: "nope"}); !isNotFound(err) {
		t.Errorf("no job: err = %v, want not_found", err)
	}

	// Taken back, the job is to see to again; given again, without a note.
	if j, err := s.Unacknowledge(ctx, &genjobs.UnacknowledgePayload{Name: "c-failing"}); err != nil || j.Acknowledged != nil {
		t.Fatalf("unacknowledge: %v, %+v", err, j)
	}
	if j, err := s.Acknowledge(ctx, &genjobs.AcknowledgePayload{Name: "c-failing"}); err != nil || j.Acknowledged == nil || j.Acknowledged.Note != nil {
		t.Fatalf("acknowledge again: %v, %+v", err, j)
	}

	// A run that fails after it is to see to again, without a word.
	sj, err := s.store.GetJobByName(ctx, "c-failing")
	if err != nil {
		t.Fatal(err)
	}
	at := s.now()
	if err := s.store.CreateRun(ctx, &store.Run{JobID: sj.ID, Trigger: store.TriggerSchedule, Status: store.StatusFailed, StartedAt: at, FinishedAt: &at}); err != nil {
		t.Fatal(err)
	}
	g, err := s.Get(ctx, &genjobs.GetPayload{Name: "c-failing"})
	if err != nil {
		t.Fatal(err)
	}
	if g.Job.State != stateFailing || g.Job.Acknowledged != nil {
		t.Errorf("failed again: state %s, acknowledged %+v", g.Job.State, g.Job.Acknowledged)
	}
	// Taking it back changes nothing then, and is no error.
	if _, err := s.Unacknowledge(ctx, &genjobs.UnacknowledgePayload{Name: "c-failing"}); err != nil {
		t.Error(err)
	}
}
