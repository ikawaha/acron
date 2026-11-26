package scheduler

import (
	"testing"
	"time"
)

func TestNormalizeSchedule(t *testing.T) {
	tests := []struct {
		in, want string
		wantErr  bool
	}{
		{"0 9 * * 1-5", "0 9 * * 1-5", false},
		{" @every 30m ", "@every 30m", false},
		{"@once 2026-11-27T10:00", "@once 2026-11-27T10:00", false},
		{"@once 2026-11-27 10:00", "@once 2026-11-27T10:00", false},
		{"@once   2026-11-27T10:00", "@once 2026-11-27T10:00", false},
		{"@once tomorrow", "", true},
		{"@once 2026-11-27T10:00:30" + time.Now().Format("Z07:00"), "", true}, // seconds
		{"0 9 * *", "", true},
	}
	for _, tt := range tests {
		got, err := NormalizeSchedule(tt.in)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("NormalizeSchedule(%q) = %q, %v; want %q, error %v", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestNormalizeScheduleWithZone(t *testing.T) {
	at := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	got, err := NormalizeSchedule("@once " + at.Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	if want := "@once " + at.Local().Format(OnceLayout); got != want {
		t.Errorf("got %q, want %q (in local time)", got, want)
	}
}

func TestNextAfterOnce(t *testing.T) {
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local)
	const expr = "@once 2026-11-27T10:00"
	if next, err := NextAfter(expr, at.Add(-time.Minute)); err != nil || next == nil || !next.Equal(at) {
		t.Errorf("before: next = %v, %v; want %v", next, err, at)
	}
	for _, now := range []time.Time{at, at.Add(time.Minute)} {
		if next, err := NextAfter(expr, now); err != nil || next != nil {
			t.Errorf("at %v: next = %v, %v; want none", now, next, err)
		}
	}
	if !IsOnce(expr) || IsOnce("@every 1h") {
		t.Error("IsOnce")
	}
}
