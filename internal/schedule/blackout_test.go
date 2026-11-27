package schedule

import (
	"strings"
	"testing"
	"time"
)

func TestParseWindow(t *testing.T) {
	for _, c := range []struct {
		in, text, err string
	}{
		{in: "02:00-04:00", text: "02:00-04:00"},
		{in: " Mon-Fri  12:00-13:00", text: "mon-fri 12:00-13:00"},
		{in: "sat,sun 00:00-24:00", text: "sat,sun 00:00-24:00"},
		{in: "23:00-01:00", text: "23:00-01:00"},
		{in: "02:00", err: "HH:MM-HH:MM"},
		{in: "02:00-02:00", err: "empty"},
		{in: "25:00-26:00", err: "HH:MM"},
		{in: "someday 01:00-02:00", err: "days"},
	} {
		w, err := ParseWindow(c.in)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: err = %v, want %q", c.in, err, c.err)
			}
			continue
		}
		if err != nil || w.Text != c.text {
			t.Errorf("%q: %q, %v", c.in, w.Text, err)
		}
	}
}

func TestBlackout(t *testing.T) {
	loc := time.UTC
	// 2026-11-27 is a Friday.
	at := func(day, h, m int) time.Time { return time.Date(2026, 11, day, h, m, 0, 0, loc) }
	b, err := ParseBlackout([]string{"02:00-04:00", "mon-fri 12:00-13:00", "fri 23:00-01:00"}, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	b.Loc = loc
	for _, c := range []struct {
		t          time.Time
		in         bool
		start, end time.Time
	}{
		{at(27, 1, 59), false, at(27, 1, 59), at(27, 1, 59)},
		{at(27, 2, 0), true, at(27, 2, 0), at(27, 4, 0)},
		{at(27, 3, 30), true, at(27, 2, 0), at(27, 4, 0)},
		{at(27, 12, 30), true, at(27, 12, 0), at(27, 13, 0)},    // Friday
		{at(28, 12, 30), false, at(28, 12, 30), at(28, 12, 30)}, // Saturday
		{at(27, 23, 30), true, at(27, 23, 0), at(28, 1, 0)},     // Friday night into Saturday
		{at(28, 0, 30), true, at(27, 23, 0), at(28, 1, 0)},
		{at(29, 0, 30), false, at(29, 0, 30), at(29, 0, 30)}, // Sunday: Saturday is not a day of it
	} {
		if got := b.In(c.t); got != c.in {
			t.Errorf("%s: in = %v", c.t, got)
		}
		if got := b.Start(c.t); !got.Equal(c.start) {
			t.Errorf("%s: start = %s, want %s", c.t, got, c.start)
		}
		if got := b.End(c.t); !got.Equal(c.end) {
			t.Errorf("%s: end = %s, want %s", c.t, got, c.end)
		}
	}
	// Windows of a job and its group in a row make one break.
	g, _ := ParseBlackout([]string{"04:00-05:00"}, "UTC")
	bs := Blackouts{b, g}
	if got := bs.End(at(27, 3, 0)); !got.Equal(at(27, 5, 0)) {
		t.Errorf("end of both = %s", got)
	}
}

func TestBlackoutCheck(t *testing.T) {
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	parse := func(tz string, ws ...string) Blackout {
		b, err := ParseBlackout(ws, tz)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	hourly := MustParse("within 1h")
	for _, c := range []struct {
		name string
		bs   Blackouts
		s    Spec
		err  string
	}{
		{"short", Blackouts{parse("UTC", "02:00-02:30")}, hourly, ""},
		{"as long as within", Blackouts{parse("UTC", "02:00-03:00")}, hourly, "without a break"},
		{"two in a row", Blackouts{parse("UTC", "02:00-02:30"), parse("UTC", "02:30-03:10")}, hourly, "1h10m"},
		{"long, not within", Blackouts{parse("UTC", "00:00-12:00")}, MustParse("daily 13:00"), ""},
		{"all the time", Blackouts{parse("UTC", "00:00-24:00")}, MustParse("daily 13:00"), "all the time"},
		{"all, in two", Blackouts{parse("UTC", "00:00-12:00"), parse("Asia/Tokyo", "21:00-09:00")}, MustParse("daily 13:00"), "all the time"},
	} {
		err := c.bs.Check(c.s, now)
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.err)
		}
	}
}
