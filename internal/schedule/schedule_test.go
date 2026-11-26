package schedule

import (
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	tests := []struct {
		in   string
		want Spec
	}{
		{"every 30m", Spec{Type: Every, Interval: "30m"}},
		{"every 90m", Spec{Type: Every, Interval: "1h30m"}},
		{"daily 18:00,9:00", Spec{Type: Daily, At: []string{"09:00", "18:00"}}},
		{"weekdays 09:00", Spec{Type: Weekdays, At: []string{"09:00"}}},
		{"thu,mon 09:00", Spec{Type: Weekly, Days: []string{"mon", "thu"}, At: []string{"09:00"}}},
		{"weekly sun 07:30", Spec{Type: Weekly, Days: []string{"sun"}, At: []string{"07:30"}}},
		{"monthly 1 10:00", Spec{Type: Monthly, Day: 1, At: []string{"10:00"}}},
		{"once 2026-11-27 10:00", Spec{Type: Once, At: []string{"2026-11-27T10:00"}}},
		{"@once 2026-11-27T10:00", Spec{Type: Once, At: []string{"2026-11-27T10:00"}}},
		{"cron 0 9 * * *", Spec{Type: Cron, Expr: "0 9 * * *"}},

		// Cron expressions that a type says the same way.
		{"0 9 * * *", Spec{Type: Daily, At: []string{"09:00"}}},
		{"30 9,18 * * *", Spec{Type: Daily, At: []string{"09:30", "18:30"}}},
		{"0 9 * * 1-5", Spec{Type: Weekdays, At: []string{"09:00"}}},
		{"0 9 * * MON-FRI", Spec{Type: Weekdays, At: []string{"09:00"}}},
		{"0 9 * * 1,4", Spec{Type: Weekly, Days: []string{"mon", "thu"}, At: []string{"09:00"}}},
		{"0 9 * * 0", Spec{Type: Weekly, Days: []string{"sun"}, At: []string{"09:00"}}},
		{"0 9 * * 0-6", Spec{Type: Daily, At: []string{"09:00"}}},
		{"0 10 1 * *", Spec{Type: Monthly, Day: 1, At: []string{"10:00"}}},
		{"*/15 * * * *", Spec{Type: Every, Interval: "15m"}},
		{"* * * * *", Spec{Type: Every, Interval: "1m"}},
		{"0 * * * *", Spec{Type: Every, Interval: "1h"}},
		{"0 */6 * * *", Spec{Type: Every, Interval: "6h"}},
		{"@hourly", Spec{Type: Every, Interval: "1h"}},
		{"@daily", Spec{Type: Daily, At: []string{"00:00"}}},
		{"CRON_TZ=Asia/Tokyo 0 9 * * *", Spec{Type: Daily, At: []string{"09:00"}, Timezone: "Asia/Tokyo"}},

		// Others stay cron.
		{"0 9 1 * 1", Spec{Type: Cron, Expr: "0 9 1 * 1"}},
		{"*/7 * * * *", Spec{Type: Cron, Expr: "*/7 * * * *"}},
		{"5 * * * *", Spec{Type: Cron, Expr: "5 * * * *"}},
		{"0 9 * 1 *", Spec{Type: Cron, Expr: "0 9 * 1 *"}},
		{"@every 30m", Spec{Type: Cron, Expr: "@every 30m"}}, // not aligned to the clock
		{"  0  9 1-7 * * ", Spec{Type: Cron, Expr: "0 9 1-7 * *"}},
	}
	for _, tt := range tests {
		got, err := Parse(tt.in)
		if err != nil {
			t.Errorf("Parse(%q): %v", tt.in, err)
			continue
		}
		if !got.Equal(tt.want) {
			t.Errorf("Parse(%q) = %+v, want %+v", tt.in, got, tt.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, in := range []string{
		"", "every 30s", "every 25h", "daily 25:00", "daily 9", "weekly 09:00", "mon,xyz 09:00",
		"monthly 32 10:00", "once tomorrow", "0 9 * *", "cron", "CRON_TZ=Nowhere/City 0 9 * * *",
	} {
		if s, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %+v, want an error", in, s)
		}
	}
}

func TestNormalize(t *testing.T) {
	for _, s := range []Spec{
		{Type: Daily, At: []string{"09:00"}, Days: []string{"mon"}}, // days of another type
		{Type: Every, Interval: "30m", At: []string{"09:00"}},
		{Type: Once, At: []string{"2026-11-27T10:00", "2026-11-28T10:00"}},
		{Type: Cron, Expr: "CRON_TZ=UTC 0 9 * * *"},
		{Type: Cron, Expr: "@once 2026-11-27T10:00"},
		{Type: "hourly"},
		{},
	} {
		if got, err := Normalize(s); err == nil {
			t.Errorf("Normalize(%+v) = %+v, want an error", s, got)
		}
	}
	got, err := Normalize(Spec{Type: Weekly, Days: []string{"Friday", "MON", "mon"}, At: []string{"9:00"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := (Spec{Type: Weekly, Days: []string{"mon", "fri"}, At: []string{"09:00"}}); !got.Equal(want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestNext(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	at := func(loc *time.Location, s string) time.Time {
		t.Helper()
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	tests := []struct {
		spec string
		from time.Time
		want []time.Time
	}{
		{"CRON_TZ=Asia/Tokyo every 30m", at(tokyo, "2026-11-26 09:10"),
			[]time.Time{at(tokyo, "2026-11-26 09:30"), at(tokyo, "2026-11-26 10:00")}},
		{"CRON_TZ=Asia/Tokyo every 90m", at(tokyo, "2026-11-26 23:00"),
			[]time.Time{at(tokyo, "2026-11-27 00:00"), at(tokyo, "2026-11-27 01:30")}},
		{"CRON_TZ=Asia/Tokyo every 7m", at(tokyo, "2026-11-26 09:10"), // not aligned: from the time asked
			[]time.Time{at(tokyo, "2026-11-26 09:17"), at(tokyo, "2026-11-26 09:24")}},
		{"CRON_TZ=Asia/Tokyo daily 18:00,09:00", at(tokyo, "2026-11-26 12:00"),
			[]time.Time{at(tokyo, "2026-11-26 18:00"), at(tokyo, "2026-11-27 09:00")}},
		{"CRON_TZ=Asia/Tokyo weekdays 09:00", at(tokyo, "2026-11-27 10:00"), // Friday
			[]time.Time{at(tokyo, "2026-11-30 09:00"), at(tokyo, "2026-12-01 09:00")}},
		{"CRON_TZ=Asia/Tokyo monthly 31 10:00", at(tokyo, "2026-11-01 00:00"), // November has no 31st
			[]time.Time{at(tokyo, "2026-12-31 10:00"), at(tokyo, "2027-01-31 10:00")}},
		{"CRON_TZ=Asia/Tokyo monthly 29 10:00", at(tokyo, "2027-02-01 00:00"), // no 29th in 2027
			[]time.Time{at(tokyo, "2027-03-29 10:00")}},
		{"CRON_TZ=Asia/Tokyo once 2026-11-27 10:00", at(tokyo, "2026-11-26 10:00"),
			[]time.Time{at(tokyo, "2026-11-27 10:00")}},
		// The day daylight saving time ends in New York has 25 hours.
		{"CRON_TZ=America/New_York every 12h", at(ny, "2026-11-01 00:00"),
			[]time.Time{at(ny, "2026-11-01 12:00"), at(ny, "2026-11-02 00:00")}},
		{"CRON_TZ=America/New_York daily 09:00", at(ny, "2026-10-31 10:00"),
			[]time.Time{at(ny, "2026-11-01 09:00"), at(ny, "2026-11-02 09:00")}},
	}
	for _, tt := range tests {
		s, err := Parse(tt.spec)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tt.spec, err)
		}
		got, err := NextN(s, tt.from, len(tt.want))
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(tt.want) {
			t.Errorf("%s from %v: got %v, want %v", tt.spec, tt.from, got, tt.want)
			continue
		}
		for i := range got {
			if !got[i].Equal(tt.want[i]) {
				t.Errorf("%s from %v: run %d at %v, want %v", tt.spec, tt.from, i, got[i], tt.want[i])
			}
		}
	}
}

func TestNextOnce(t *testing.T) {
	s, err := Parse("once 2026-11-27 10:00")
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local)
	if next, err := Next(s, when.Add(-time.Minute)); err != nil || next == nil || !next.Equal(when) {
		t.Errorf("before: next = %v, %v; want %v", next, err, when)
	}
	for _, now := range []time.Time{when, when.Add(time.Minute)} {
		if next, err := Next(s, now); err != nil || next != nil {
			t.Errorf("at %v: next = %v, %v; want none", now, next, err)
		}
	}
	// A time with a zone is kept in the time zone of the schedule.
	s, err = Normalize(Spec{Type: Once, At: []string{"2026-11-27T01:00:00Z"}, Timezone: "Asia/Tokyo"})
	if err != nil || s.At[0] != "2026-11-27T10:00" {
		t.Errorf("once with a zone = %+v, %v", s, err)
	}
}

func TestText(t *testing.T) {
	tests := []struct{ spec, ja, en string }{
		{"every 30m", "30 分ごと", "every 30 minutes"},
		{"every 1h", "1 時間ごと", "every hour"},
		{"every 90m", "90 分ごと", "every 90 minutes"},
		{"daily 09:00,18:00", "毎日 9:00 と 18:00", "every day at 9:00 and 18:00"},
		{"daily 00:30,12:00,18:00", "毎日 0:30、12:00、18:00", "every day at 0:30, 12:00 and 18:00"},
		{"weekdays 09:00", "平日 9:00", "weekdays at 9:00"},
		{"mon,thu 09:00", "毎週 月・木 9:00", "every Mon, Thu at 9:00"},
		{"monthly 1 10:00", "毎月 1 日 10:00", "on day 1 of every month at 10:00"},
		{"once 2026-11-27 10:00", "2026-11-27 10:00 に 1 回", "once at 2026-11-27 10:00"},
		{"0 9 1 * 1", "cron 0 9 1 * 1", "cron 0 9 1 * 1"},
		{"CRON_TZ=UTC daily 09:00", "毎日 9:00 (UTC)", "every day at 9:00 (UTC)"},
	}
	for _, tt := range tests {
		s, err := Parse(tt.spec)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tt.spec, err)
		}
		if got := Text(s, Ja); got != tt.ja {
			t.Errorf("Text(%q, ja) = %q, want %q", tt.spec, got, tt.ja)
		}
		if got := Text(s, En); got != tt.en {
			t.Errorf("Text(%q, en) = %q, want %q", tt.spec, got, tt.en)
		}
	}
}

// A schedule without a timezone runs in time.Local, whatever the location
// of the time it is given; one with a timezone runs in it.
func TestNextInLocal(t *testing.T) {
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	ny, _ := time.LoadLocation("America/New_York")
	prev := time.Local
	time.Local = tokyo
	t.Cleanup(func() { time.Local = prev })

	from := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC) // 09:00 in Tokyo
	for _, c := range []struct {
		spec Spec
		want time.Time
	}{
		{MustParse("daily 10:00"), time.Date(2026, 11, 27, 10, 0, 0, 0, tokyo)},
		{Spec{Type: Daily, At: []string{"10:00"}, Timezone: "America/New_York"}, time.Date(2026, 11, 27, 10, 0, 0, 0, ny)},
	} {
		got, err := Next(c.spec, from)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(c.want) {
			t.Errorf("%+v: next = %v, want %v", c.spec, got, c.want)
		}
		runs, err := NextN(c.spec, from, 1)
		if err != nil || len(runs) != 1 || !runs[0].Equal(c.want) {
			t.Errorf("%+v: next runs = %v, %v, want %v", c.spec, runs, err, c.want)
		}
	}
}
