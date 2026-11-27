package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestEvents(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	var heard []Event
	st.OnEvent(func(e Event) { heard = append(heard, e) })

	for i, kind := range []string{EventFailed, EventStillFailing, EventRecovered} {
		e := &Event{Kind: kind, JobID: 1, JobName: "j", RunID: int64(10 + i), Status: StatusFailed, Failures: i + 1, Error: "boom", ErrorKind: ErrorTransient}
		if err := st.AddEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
		if e.ID != int64(i+1) || e.At.IsZero() {
			t.Errorf("event %d: id %d, at %v", i, e.ID, e.At)
		}
	}
	if len(heard) != 3 || heard[2].Kind != EventRecovered {
		t.Errorf("heard %+v", heard)
	}
	all, err := st.Events(ctx, 0, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].Kind != EventFailed || all[1].Failures != 2 || all[2].RunID != 12 || all[0].Error != "boom" || all[0].ErrorKind != ErrorTransient {
		t.Errorf("events = %+v", all)
	}
	// After an ID, at most limit: the newest ones, oldest first.
	if got, _ := st.Events(ctx, 1, time.Time{}, 1); len(got) != 1 || got[0].ID != 3 {
		t.Errorf("after 1, limit 1 = %+v", got)
	}
	if last, _ := st.LastEventID(ctx); last != 3 {
		t.Errorf("last = %d", last)
	}

	// A file error is an event when it is new or changes, not again.
	for _, msg := range []string{"bad", "bad", "worse"} {
		if err := st.SetFileError(ctx, "x", msg); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := st.Events(ctx, 3, time.Time{}, 10)
	if len(got) != 2 || got[0].Kind != EventFileError || got[0].Error != "bad" || got[1].Error != "worse" {
		t.Errorf("file error events = %+v", got)
	}
}

func TestEventsKept(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	for range KeepEvents + 5 {
		if err := st.AddEvent(ctx, &Event{Kind: EventFailed, JobName: "j"}); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := st.Events(ctx, 0, time.Time{}, KeepEvents+10)
	if len(all) != KeepEvents || all[0].ID != 6 {
		t.Errorf("kept %d, first %d", len(all), all[0].ID)
	}
}

func TestFailureState(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	addRuns(t, st, j.ID, StatusFailed, StatusDenied)
	f, err := st.JobFailureState(ctx, j.ID)
	if err != nil || f.Failures != 2 || f.NotifiedAt != nil {
		t.Fatalf("state = %+v, %v", f, err)
	}
	at := time.Unix(1000, 0)
	if err := st.SetNotified(ctx, j.ID, &at); err != nil {
		t.Fatal(err)
	}
	if f, _ := st.JobFailureState(ctx, j.ID); f.NotifiedAt == nil || !f.NotifiedAt.Equal(at) {
		t.Errorf("notified = %v", f.NotifiedAt)
	}
	if _, err := st.JobFailureState(ctx, 999); err != ErrNotFound {
		t.Errorf("no job: %v", err)
	}
}

func TestEventsSince(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	base := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	for i := range 4 {
		if err := st.AddEvent(ctx, &Event{Kind: EventFailed, JobName: "j", At: base.Add(time.Duration(i) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(es []Event) []int64 {
		var out []int64
		for _, e := range es {
			out = append(out, e.ID)
		}
		return out
	}
	for _, c := range []struct {
		after int64
		since time.Time
		want  []int64
	}{
		{0, base.Add(2 * time.Hour), []int64{3, 4}},
		{3, base, []int64{4}},
		{1, base.Add(time.Hour), []int64{2, 3, 4}},
		{0, base.Add(5 * time.Hour), nil},
	} {
		got, err := st.Events(ctx, c.after, c.since, 10)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(ids(got)) != fmt.Sprint(c.want) {
			t.Errorf("after %d since %v: %v, want %v", c.after, c.since.Format("15:04"), ids(got), c.want)
		}
	}
}
