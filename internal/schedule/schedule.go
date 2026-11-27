// Package schedule describes when a job runs: a type with its fields (every
// 30 minutes, daily at 9:00, ...), or a cron expression for what those do not
// cover. It reads the short forms people write, checks a schedule, computes
// its next run times and describes it in words.
package schedule

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// Types of schedules.
const (
	Every    = "every"    // every Interval, aligned to the clock when it divides a day
	Daily    = "daily"    // every day at At
	Weekdays = "weekdays" // Monday to Friday at At
	Weekly   = "weekly"   // on Days at At
	Monthly  = "monthly"  // on day Day of each month at At
	Once     = "once"     // one time, at At[0]
	Cron     = "cron"     // a cron expression, Expr
	Within   = "within"   // within Within of the last success (or start), not before MinInterval
)

// Types lists the types of schedules.
var Types = []string{Every, Daily, Weekdays, Weekly, Monthly, Once, Cron, Within}

// Anchors of a within schedule: what its times count from.
const (
	AnchorSuccess = "success" // the end of the last run that succeeded (the default)
	AnchorStart   = "start"   // the start of the last run that ended, whether it succeeded or failed
)

// DayNames are the names of the days of the week, in the order of time.Weekday.
var DayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// OnceLayout is the canonical form of the time of a once schedule.
const OnceLayout = "2006-01-02T15:04"

// onceLayouts are the accepted forms of the time of a once schedule. The ones
// without a zone are in the time zone of the schedule.
var onceLayouts = []string{OnceLayout, "2006-01-02 15:04", time.RFC3339}

// Spec is a schedule. Only the fields of its type are set.
type Spec struct {
	Type     string   `json:"type"`
	Interval string   `json:"interval,omitempty"` // every: 30m, 2h, 1h30m
	At       []string `json:"at,omitempty"`       // times of day as HH:MM; once: one time as OnceLayout
	Days     []string `json:"days,omitempty"`     // weekly: DayNames, in the order of the week
	Day      int      `json:"day,omitempty"`      // monthly: 1 to 31
	Expr     string   `json:"expr,omitempty"`     // cron
	Timezone string   `json:"timezone,omitempty"` // IANA name; empty for the time zone of acron (time.Local)

	// within: the next run is due Within after the anchor, and is not queued
	// before MinInterval after it (half of Within when empty). A run that
	// failed is run again RetryAfter after it ended (5m when empty).
	Within      string `json:"within,omitempty"`
	MinInterval string `json:"min_interval,omitempty"`
	Anchor      string `json:"anchor,omitempty"` // AnchorStart, or empty for AnchorSuccess
	RetryAfter  string `json:"retry_after,omitempty"`
}

// Equal reports whether two normalized schedules are the same.
func (s Spec) Equal(o Spec) bool {
	a, _ := json.Marshal(s)
	b, _ := json.Marshal(o)
	return string(a) == string(b)
}

// IsOnce reports whether the schedule runs one time only.
func (s Spec) IsOnce() bool { return s.Type == Once }

// IsWithin reports whether the schedule runs within a time of the previous
// run, rather than at times of the clock.
func (s Spec) IsWithin() bool { return s.Type == Within }

// parser reads standard 5-field cron expressions and descriptors such as
// @hourly and @every 1h30m.
var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// Normalize checks a schedule and returns it in canonical form: times as
// HH:MM, days in the order of the week, the interval as 30m or 1h30m, the
// time of once in its time zone to the minute.
func Normalize(s Spec) (Spec, error) {
	out := Spec{Type: s.Type, Timezone: strings.TrimSpace(s.Timezone)}
	loc, err := location(out.Timezone)
	if err != nil {
		return Spec{}, err
	}
	allowed := map[string]bool{}
	switch s.Type {
	case Every:
		d, err := parseInterval(s.Interval)
		if err != nil {
			return Spec{}, err
		}
		out.Interval = formatInterval(d)
		allowed["interval"] = true
	case Daily, Weekdays, Weekly, Monthly:
		if out.At, err = normalizeTimes(s.At); err != nil {
			return Spec{}, err
		}
		allowed["at"] = true
		if s.Type == Weekly {
			if out.Days, err = normalizeDays(s.Days); err != nil {
				return Spec{}, err
			}
			allowed["days"] = true
		}
		if s.Type == Monthly {
			if s.Day < 1 || s.Day > 31 {
				return Spec{}, fmt.Errorf("day %d: give the day of the month, 1 to 31", s.Day)
			}
			out.Day = s.Day
			allowed["day"] = true
		}
	case Once:
		if len(s.At) != 1 {
			return Spec{}, errors.New("a once schedule takes one time in at, as YYYY-MM-DDTHH:MM")
		}
		t, err := parseOnce(s.At[0], loc)
		if err != nil {
			return Spec{}, err
		}
		out.At = []string{t.Format(OnceLayout)}
		allowed["at"] = true
	case Cron:
		expr := strings.Join(strings.Fields(s.Expr), " ")
		if expr == "" {
			return Spec{}, errors.New("a cron schedule needs expr, such as \"0 9 * * 1-5\"")
		}
		if strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ=") {
			return Spec{}, errors.New("give the time zone of a cron schedule in timezone, not in expr")
		}
		if strings.HasPrefix(expr, "@once") {
			return Spec{}, errors.New("@once is not a cron expression: use the type once")
		}
		if _, err := parser.Parse(expr); err != nil {
			return Spec{}, fmt.Errorf("cron expression %q: %w", expr, err)
		}
		out.Expr = expr
		allowed["expr"] = true
	case Within:
		if err := normalizeWithin(s, &out); err != nil {
			return Spec{}, err
		}
		for _, f := range []string{"within", "min_interval", "anchor", "retry_after"} {
			allowed[f] = true
		}
	case "":
		return Spec{}, fmt.Errorf("the schedule needs a type: %s", strings.Join(Types, ", "))
	default:
		return Spec{}, fmt.Errorf("schedule type %q: use %s", s.Type, strings.Join(Types, ", "))
	}
	// Fields of other types are mistakes, such as days on a daily schedule.
	for name, set := range map[string]bool{
		"interval": s.Interval != "", "at": len(s.At) > 0, "days": len(s.Days) > 0, "day": s.Day != 0, "expr": s.Expr != "",
		"within": s.Within != "", "min_interval": s.MinInterval != "", "anchor": s.Anchor != "", "retry_after": s.RetryAfter != "",
	} {
		if set && !allowed[name] {
			return Spec{}, fmt.Errorf("a %s schedule does not take %s", s.Type, name)
		}
	}
	return out, nil
}

func location(name string) (*time.Location, error) {
	if name == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("timezone %q: give an IANA time zone such as Asia/Tokyo, or leave it out for the time zone of acron", name)
	}
	return loc, nil
}

// parseInterval reads the interval of an every schedule: whole minutes, from
// 1m to 24h.
func parseInterval(v string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil || d < time.Minute || d > 24*time.Hour || d%time.Minute != 0 {
		return 0, fmt.Errorf("interval %q: give whole minutes from 1m to 24h, such as 30m, 2h or 1h30m", v)
	}
	return d, nil
}

func formatInterval(d time.Duration) string {
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}

// clock is a time of day.
type clock struct{ h, m int }

func (c clock) String() string { return fmt.Sprintf("%02d:%02d", c.h, c.m) }

func parseClock(v string) (clock, error) {
	h, m, ok := strings.Cut(strings.TrimSpace(v), ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || len(m) != 2 || len(h) > 2 || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return clock{}, fmt.Errorf("time %q: write a time of day as HH:MM, such as 09:00", v)
	}
	return clock{hh, mm}, nil
}

// normalizeTimes sorts the times of day and drops repeats.
func normalizeTimes(at []string) ([]string, error) {
	if len(at) == 0 {
		return nil, errors.New("the schedule needs at least one time in at, as HH:MM")
	}
	out := make([]string, 0, len(at))
	for _, v := range at {
		c, err := parseClock(v)
		if err != nil {
			return nil, err
		}
		out = append(out, c.String())
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func normalizeDays(days []string) ([]string, error) {
	if len(days) == 0 {
		return nil, fmt.Errorf("a weekly schedule needs days: %s", strings.Join(DayNames, ", "))
	}
	seen := make([]bool, 7)
	for _, d := range days {
		i := dayIndex(d)
		if i < 0 {
			return nil, fmt.Errorf("day %q: use %s", d, strings.Join(DayNames, ", "))
		}
		seen[i] = true
	}
	var out []string
	for _, i := range []int{1, 2, 3, 4, 5, 6, 0} { // from Monday
		if seen[i] {
			out = append(out, DayNames[i])
		}
	}
	return out, nil
}

// dayIndex returns the time.Weekday of a day name (mon, Monday, ...), or -1.
func dayIndex(name string) int {
	n := strings.ToLower(strings.TrimSpace(name))
	if len(n) < 3 {
		return -1
	}
	for i, d := range DayNames {
		full := strings.ToLower(time.Weekday(i).String())
		if n == d || n == full {
			return i
		}
	}
	return -1
}

func parseOnce(v string, loc *time.Location) (time.Time, error) {
	v = strings.TrimSpace(v)
	for _, layout := range onceLayouts {
		if t, err := time.ParseInLocation(layout, v, loc); err == nil {
			if t.Second() != 0 || t.Nanosecond() != 0 {
				return time.Time{}, fmt.Errorf("time %q: the time of a once schedule is to the minute", v)
			}
			return t.In(loc), nil
		}
	}
	return time.Time{}, fmt.Errorf("time %q: write the time of a once schedule as YYYY-MM-DDTHH:MM", v)
}

// Next returns the first run time of a normalized schedule strictly after t,
// or nil when the schedule has no more runs (a once schedule whose time has
// passed). A schedule without a timezone runs in time.Local, whatever the
// location of t.
func Next(s Spec, t time.Time) (*time.Time, error) {
	c, err := compile(s)
	if err != nil {
		return nil, err
	}
	// The parser reads a schedule without a time zone in the location of the
	// time it is given, not in time.Local.
	next := c.Next(t.In(time.Local))
	if next.IsZero() {
		return nil, nil
	}
	return &next, nil
}

// NextN returns up to n run times of a normalized schedule after t. A within
// schedule has none: its times follow its runs (see PlanWithin).
func NextN(s Spec, t time.Time, n int) ([]time.Time, error) {
	if s.IsWithin() {
		return nil, nil
	}
	c, err := compile(s)
	if err != nil {
		return nil, err
	}
	var out []time.Time
	t = t.In(time.Local) // as in Next
	for len(out) < n {
		t = c.Next(t)
		if t.IsZero() {
			break
		}
		out = append(out, t)
	}
	return out, nil
}

// compile turns a normalized schedule into something that computes its run times.
func compile(s Spec) (cron.Schedule, error) {
	loc, err := location(s.Timezone)
	if err != nil {
		return nil, err
	}
	switch s.Type {
	case Every:
		d, err := parseInterval(s.Interval)
		if err != nil {
			return nil, err
		}
		return everySchedule{d: d, loc: loc}, nil
	case Once:
		if len(s.At) != 1 {
			return nil, errors.New("a once schedule takes one time")
		}
		at, err := parseOnce(s.At[0], loc)
		if err != nil {
			return nil, err
		}
		return onceSchedule{at: at}, nil
	case Cron:
		return parser.Parse(tzPrefix(s.Timezone) + s.Expr)
	case Within:
		return nil, errors.New("a within schedule has no times of the clock: its times follow its runs")
	}
	dom, dow := "*", "*"
	switch s.Type {
	case Daily:
	case Weekdays:
		dow = "1-5"
	case Weekly:
		var ds []string
		for _, d := range s.Days {
			ds = append(ds, strconv.Itoa(dayIndex(d)))
		}
		dow = strings.Join(ds, ",")
	case Monthly:
		dom = strconv.Itoa(s.Day)
	default:
		return nil, fmt.Errorf("schedule type %q: use %s", s.Type, strings.Join(Types, ", "))
	}
	var all anySchedule
	for _, at := range s.At {
		c, err := parseClock(at)
		if err != nil {
			return nil, err
		}
		cs, err := parser.Parse(fmt.Sprintf("%s%d %d %s * %s", tzPrefix(s.Timezone), c.m, c.h, dom, dow))
		if err != nil {
			return nil, err
		}
		all = append(all, cs)
	}
	return all, nil
}

func tzPrefix(tz string) string {
	if tz == "" {
		return ""
	}
	return "CRON_TZ=" + tz + " "
}

// anySchedule runs at the times of any of its schedules.
type anySchedule []cron.Schedule

func (a anySchedule) Next(t time.Time) time.Time {
	var next time.Time
	for _, s := range a {
		if n := s.Next(t); !n.IsZero() && (next.IsZero() || n.Before(next)) {
			next = n
		}
	}
	return next
}

// everySchedule runs every d. An interval that divides a day runs at its
// multiples from midnight (every 30m at :00 and :30, every 90m at 0:00,
// 1:30, ...). Another runs d after the time it is asked about, which the
// scheduler makes the previous run time.
type everySchedule struct {
	d   time.Duration
	loc *time.Location
}

func (e everySchedule) Next(t time.Time) time.Time {
	step := int(e.d / time.Minute)
	if 1440%step != 0 {
		return t.Truncate(time.Minute).Add(e.d)
	}
	lt := t.In(e.loc)
	day := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, e.loc)
	for slot := (lt.Hour()*60+lt.Minute())/step*step + step; ; slot += step {
		if slot >= 1440 {
			day = day.AddDate(0, 0, 1)
			slot = 0
		}
		next := time.Date(day.Year(), day.Month(), day.Day(), slot/60, slot%60, 0, 0, e.loc)
		if next.After(t) {
			return next
		}
	}
}

// onceSchedule runs one time.
type onceSchedule struct{ at time.Time }

func (o onceSchedule) Next(t time.Time) time.Time {
	if o.at.After(t) {
		return o.at
	}
	return time.Time{}
}
