package schedule

import (
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
)

// The cron expressions and their run times must stay those of
// github.com/robfig/cron/v3, which acron used before: these tests compare
// parseCron with it, for what it accepts and for the times it computes.

var robfig = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// cronCases are expressions written by hand: the forms, the edges and the
// quirks (*-5 is *, a/n runs to the end, */1 is still *, ...).
var cronCases = []string{
	"* * * * *", "? ? ? ? ?", "0 9 * * *", "0 9 * * 1-5", "0 9 * * MON-FRI", "0 9 * * mon,Thu",
	"30 9,18 * * *", "*/15 * * * *", "*/7 * * * *", "*/1 * * * *", "5/10 * * * *", "0-30/10 * * * *",
	"0 */6 * * *", "0 9 1 * *", "0 9 31 * *", "0 9 30 2 *", "0 9 29 2 *", "0 9 1 * 1", "0 9 1-7 * 1",
	"0 9 */2 * 1", "0 9 * * */2", "0 9 ? * 1", "0 9 1 ? *", "0 9 * JAN-MAR *", "0 9 * jan,Jul,DEC *",
	"0 9 * */3 *", "59 23 31 12 *", "0 0 1 1 *", "0 2 * * *", "30 2 * * *", "0 1 * * *", "30 1 * * *",
	"0 0 * * *", "0 3 * * 0", "15 0 * * *", "45 23 * * *", "*-5 * * * *", "*-5/2 * * * *", "1,,2 * * * *",
	", * * * *", "0 9 * * 0-6", "0 0 31 4 *", "+5 * * * *", "007 * * * *", "0 0 L * *", "0 9 * * 7",
	"60 * * * *", "0 24 * * *", "0 0 0 * *", "0 0 32 * *", "0 0 * 0 *", "0 0 * 13 *", "5-1 * * * *",
	"*/0 * * * *", "1/2/3 * * * *", "1-2-3 * * * *", "-1 * * * *", "a * * * *", "0 0 * * mon-",
	"0 0 * foo *", "0 9 * *", "0 9 * * * *", "0 9 * * 1 2", "", "@yearly", "@annually", "@monthly",
	"@weekly", "@daily", "@midnight", "@hourly", "@every 30m", "@every 1h30m", "@every 90s",
	"@every 1.5s", "@every 0s", "@every -5m", "@every 500ms", "@every", "@every ", "@every  1h",
	"@Daily", "@reboot", "@", "@every 1x",
}

// randomCron writes an expression of 5 fields from parts that are mostly
// valid, sometimes not.
func randomCron(r *rand.Rand) string {
	fields := []struct {
		min, max int
		names    []string
	}{{0, 59, nil}, {0, 23, nil}, {1, 31, nil}, {1, 12, []string{"jan", "Feb", "MAR", "jun", "dec"}}, {0, 6, []string{"sun", "Mon", "FRI", "sat"}}}
	var out []string
	for _, f := range fields {
		value := func() string {
			if f.names != nil && r.IntN(5) == 0 {
				return f.names[r.IntN(len(f.names))]
			}
			return strconv.Itoa(f.min - 1 + r.IntN(f.max-f.min+3)) // one out of range on each side
		}
		var parts []string
		for range 1 + r.IntN(3) {
			var p string
			switch r.IntN(6) {
			case 0:
				p = "*"
			case 1:
				p = value()
			case 2, 3:
				p = value() + "-" + value()
			case 4:
				p = []string{"*", "?"}[r.IntN(2)] + "/" + strconv.Itoa(r.IntN(13))
			case 5:
				p = value() + "/" + strconv.Itoa(1+r.IntN(12))
			}
			parts = append(parts, p)
		}
		out = append(out, strings.Join(parts, ","))
	}
	return strings.Join(out, " ")
}

var cronZones = []string{
	"UTC", "Asia/Tokyo", "America/New_York", "America/Sao_Paulo", "Europe/London",
	"Australia/Lord_Howe", "Asia/Kolkata", "Asia/Kathmandu", "Pacific/Chatham",
}

// cronTimes returns times to start from in loc: around each change of
// daylight saving time in 2025 and 2026, at the ends of months and years,
// and some at random.
func cronTimes(t *testing.T, r *rand.Rand, loc *time.Location) []time.Time {
	t.Helper()
	var out []time.Time
	add := func(at time.Time) {
		for _, d := range []time.Duration{-25 * time.Hour, -2 * time.Hour, -time.Hour, -30 * time.Minute, -time.Second, 0, 1500 * time.Millisecond, time.Hour} {
			out = append(out, at.Add(d))
		}
	}
	for at := time.Date(2025, 1, 1, 0, 0, 0, 0, loc); at.Year() < 2027; at = at.Add(time.Hour) {
		_, o1 := at.Zone()
		_, o2 := at.Add(time.Hour).Zone()
		if o1 != o2 {
			add(at.Add(time.Hour))
		}
	}
	for _, y := range []int{2024, 2025} {
		add(time.Date(y, 2, 28, 23, 59, 30, 0, loc))
		add(time.Date(y, 12, 31, 23, 59, 59, 0, loc))
	}
	for range 20 {
		out = append(out, time.Unix(time.Date(2018, 1, 1, 0, 0, 0, 0, time.UTC).Unix()+r.Int64N(10*365*86400), r.Int64N(1e9)).In(loc))
	}
	return out
}

func TestParseCronAcceptsWhatRobfigDoes(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	exprs := append([]string{}, cronCases...)
	for range 20000 {
		exprs = append(exprs, randomCron(r))
	}
	accepted := 0
	for _, expr := range exprs {
		_, want := robfig.Parse(expr)
		_, got := parseCron(expr, time.Local)
		if (got == nil) != (want == nil) {
			t.Errorf("parseCron(%q): error %v, robfig/cron: %v", expr, got, want)
		}
		if got == nil {
			accepted++
		}
	}
	if accepted < len(exprs)/20 {
		t.Errorf("only %d of %d expressions were accepted: the test sees too few times", accepted, len(exprs))
	}
}

func TestParseCronNextAsRobfig(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var exprs []string
	for _, e := range cronCases {
		if _, err := robfig.Parse(e); err == nil {
			exprs = append(exprs, e)
		}
	}
	for len(exprs) < len(cronCases)+150 {
		if e := randomCron(r); func() bool { _, err := robfig.Parse(e); return err == nil }() {
			exprs = append(exprs, e)
		}
	}
	for _, zone := range append([]string{""}, cronZones...) {
		loc, err := location(zone)
		if err != nil {
			t.Fatal(err)
		}
		starts := cronTimes(t, r, loc)
		for _, expr := range exprs {
			prefix := ""
			if zone != "" {
				prefix = "CRON_TZ=" + zone + " "
			}
			want, err := robfig.Parse(prefix + expr)
			if err != nil {
				t.Fatal(err)
			}
			got, err := parseCron(expr, loc)
			if err != nil {
				t.Fatalf("parseCron(%q): %v", expr, err)
			}
			for _, start := range starts {
				// Next from Next, as the scheduler does, a few times.
				g, w := start.In(time.Local), start.In(time.Local)
				for i := range 4 {
					g, w = got.Next(g), want.Next(w)
					if !g.Equal(w) || g.Location() != w.Location() {
						t.Errorf("%q in %q, %d after %v: %v, robfig/cron: %v", expr, zone, i+1, start, g, w)
						break
					}
					if g.IsZero() {
						break
					}
				}
				if g.IsZero() && w.IsZero() {
					// A time that never comes (Feb 30): each Next searches
					// five years, and one start shows it.
					break
				}
			}
		}
	}
}
