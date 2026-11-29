package service

import (
	"context"
	"strings"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
)

func TestSpread(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 10, 0, 30, 0, time.Local)
	s, st := newTestService(t, now)
	sp := onceSpec(t, "daily 09:00")
	sp.Name, sp.Schedule, sp.Spread = "hourly", apiSchedule("0 * * * *"), ptr("30m")
	res, err := s.Create(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	j := mustJob(t, st, "hourly")
	off := j.Offset()
	if res.Spread == nil || *res.Spread != "30m" {
		t.Errorf("spread = %v", res.Spread)
	}
	// The next run is the offset after 10:00, or after 11:00 if 10:00 + offset has passed.
	want := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local).Add(off)
	if !want.After(now) {
		want = want.Add(time.Hour)
	}
	if j.NextRunAt == nil || !j.NextRunAt.Equal(want) {
		t.Errorf("next run = %v, want %s (offset %s)", j.NextRunAt, want, off)
	}
	if len(res.NextRuns) != 3 || res.NextRuns[1] != formatTime(want.Add(time.Hour)) {
		t.Errorf("next runs = %v", res.NextRuns)
	}
	if !strings.Contains(res.ScheduleText, "spread 30m") {
		t.Errorf("schedule text = %q", res.ScheduleText)
	}

	// Taking the spread away puts the runs back at the times of the schedule.
	up, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "hourly", Spread: ptr("")})
	if err != nil {
		t.Fatal(err)
	}
	j = mustJob(t, st, "hourly")
	if up.Spread != nil || j.NextRunAt == nil || !j.NextRunAt.Equal(time.Date(2026, 11, 29, 11, 0, 0, 0, time.Local)) {
		t.Errorf("after clearing: spread %v, next %v", up.Spread, j.NextRunAt)
	}

	// Not for within.
	sp = onceSpec(t, "daily 09:00")
	sp.Name, sp.Schedule, sp.Spread = "w", apiSchedule("within 1h"), ptr("10m")
	if _, err := s.Create(ctx, sp); err == nil {
		t.Error("within with spread: no error")
	}
}
