package schedule

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Window is a time when runs do not start: on some days of the week (all
// of them when none are given), from Start to End, minutes from midnight. A
// window whose End is not after its Start goes on into the next day, which
// does not have to be one of its days ("fri 23:00-01:00" ends on Saturday).
type Window struct {
	Days       [7]bool // by time.Weekday; all false for every day
	Start, End int     // minutes from midnight; End may be 1440 (24:00)
	Text       string  // as written, normalized
}

// Blackout is the windows of a job or a group, in a time zone.
type Blackout struct {
	Windows []Window
	Loc     *time.Location
}

// ParseWindow reads a window: "02:00-04:00", "mon-fri 12:00-13:00",
// "sat,sun 00:00-24:00" or "23:00-01:00".
func ParseWindow(v string) (Window, error) {
	v = strings.ToLower(strings.Join(strings.Fields(v), " "))
	days, span, ok := strings.Cut(v, " ")
	if !ok {
		days, span = "", v
	}
	from, to, ok := strings.Cut(span, "-")
	if !ok {
		return Window{}, fmt.Errorf("blackout %q: write HH:MM-HH:MM, after the days if any, such as mon-fri 12:00-13:00", v)
	}
	w := Window{}
	start, err := parseClock(from)
	if err != nil {
		return Window{}, fmt.Errorf("blackout %q: %w", v, err)
	}
	w.Start = start.h*60 + start.m
	if strings.TrimSpace(to) == "24:00" {
		w.End = 1440
	} else {
		end, err := parseClock(to)
		if err != nil {
			return Window{}, fmt.Errorf("blackout %q: %w", v, err)
		}
		w.End = end.h*60 + end.m
	}
	if w.Start == w.End {
		return Window{}, fmt.Errorf("blackout %q: the window is empty; write 00:00-24:00 for a whole day", v)
	}
	if days != "" {
		if err := parseDays(days, &w.Days); err != nil {
			return Window{}, fmt.Errorf("blackout %q: %w", v, err)
		}
	}
	w.Text = v
	return w, nil
}

// parseDays reads the days of a window: mon, mon-fri, sat,sun, fri-mon.
func parseDays(v string, out *[7]bool) error {
	for part := range strings.SplitSeq(v, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a := dayIndex(lo)
		b := a
		if isRange {
			b = dayIndex(hi)
		}
		if a < 0 || b < 0 {
			return fmt.Errorf("days %q: use %s, as mon, mon-fri or sat,sun", v, strings.Join(DayNames, ", "))
		}
		for d := a; ; d = (d + 1) % 7 {
			out[d] = true
			if d == b {
				break
			}
		}
	}
	return nil
}

// ParseBlackout reads the windows of a job or a group, in the time zone
// named tz (empty for the time zone of acron).
func ParseBlackout(windows []string, tz string) (Blackout, error) {
	loc, err := location(tz)
	if err != nil {
		return Blackout{}, err
	}
	b := Blackout{Loc: loc}
	for _, v := range windows {
		w, err := ParseWindow(v)
		if err != nil {
			return Blackout{}, err
		}
		b.Windows = append(b.Windows, w)
	}
	return b, nil
}

// NormalizeBlackout checks the windows and returns them as ParseWindow
// writes them.
func NormalizeBlackout(windows []string) ([]string, error) {
	var out []string
	for _, v := range windows {
		w, err := ParseWindow(v)
		if err != nil {
			return nil, err
		}
		out = append(out, w.Text)
	}
	return out, nil
}

func (w Window) on(d time.Weekday) bool {
	if w.Days == [7]bool{} {
		return true
	}
	return w.Days[d]
}

// covers reports whether the window covers the minute m of a day of the
// week d.
func (w Window) covers(d time.Weekday, m int) bool {
	if w.Start < w.End {
		return w.on(d) && m >= w.Start && m < w.End
	}
	return (w.on(d) && m >= w.Start) || (w.on((d+6)%7) && m < w.End)
}

// In reports whether t is in a window.
func (b Blackout) In(t time.Time) bool {
	if len(b.Windows) == 0 {
		return false
	}
	lt := t.In(b.Loc)
	m := lt.Hour()*60 + lt.Minute()
	for _, w := range b.Windows {
		if w.covers(lt.Weekday(), m) {
			return true
		}
	}
	return false
}

// maxScan bounds how far the scans of the windows go: past a week, the
// windows repeat.
const maxScan = 8 * 24 * time.Hour

// End returns when the windows that t is in are over: the first minute
// after t in no window. It is t when t is in none.
func (b Blackout) End(t time.Time) time.Time {
	if !b.In(t) {
		return t
	}
	m := t.Truncate(time.Minute)
	for end := m.Add(maxScan); m.Before(end); m = m.Add(time.Minute) {
		if !b.In(m) {
			return m
		}
	}
	return m
}

// Start returns when the windows that t is in began: the first minute of
// them, at or before t. It is t when t is in none.
func (b Blackout) Start(t time.Time) time.Time {
	if !b.In(t) {
		return t
	}
	m := t.Truncate(time.Minute)
	for end := m.Add(-maxScan); m.After(end); m = m.Add(-time.Minute) {
		if !b.In(m.Add(-time.Minute)) {
			return m
		}
	}
	return m
}

// Blackouts are the windows of a job and of its groups, each in its own
// time zone: a time is in them when it is in any.
type Blackouts []Blackout

// In reports whether t is in a window of any.
func (bs Blackouts) In(t time.Time) bool {
	for _, b := range bs {
		if b.In(t) {
			return true
		}
	}
	return false
}

// End returns the first minute after t in no window of any; t when t is in none.
func (bs Blackouts) End(t time.Time) time.Time {
	if !bs.In(t) {
		return t
	}
	m := t.Truncate(time.Minute)
	for end := m.Add(maxScan); m.Before(end); m = m.Add(time.Minute) {
		if !bs.In(m) {
			return m
		}
	}
	return m
}

// Start returns the first minute of the windows t is in; t when it is in none.
func (bs Blackouts) Start(t time.Time) time.Time {
	if !bs.In(t) {
		return t
	}
	m := t.Truncate(time.Minute)
	for end := m.Add(-maxScan); m.After(end); m = m.Add(-time.Minute) {
		if !bs.In(m.Add(-time.Minute)) {
			return m
		}
	}
	return m
}

// Longest returns the longest time in the windows without a break, in the
// two weeks from t, by the minute; and whether the windows cover all of it.
func (bs Blackouts) Longest(t time.Time) (time.Duration, bool) {
	const span = 14 * 24 * 60
	m := t.Truncate(time.Minute)
	longest, run, all := 0, 0, true
	for i := 0; i < span; i++ {
		if bs.In(m.Add(time.Duration(i) * time.Minute)) {
			run++
			longest = max(longest, run)
		} else {
			run, all = 0, false
		}
	}
	return time.Duration(longest) * time.Minute, all
}

// Check rejects windows that leave no time to run, or, for a job of a
// within schedule, a break longer than its within.
func (bs Blackouts) Check(s Spec, now time.Time) error {
	longest, all := bs.Longest(now)
	if all {
		return errors.New("blackout: the windows of the job and its groups cover all the time, so the job would never start")
	}
	if !s.IsWithin() {
		return nil
	}
	p, err := s.WithinParams()
	if err != nil {
		return err
	}
	if longest >= p.Within {
		return fmt.Errorf("blackout: the windows of the job and its groups go on for %s without a break, as long as within %s or longer: the job could not run in time", formatInterval(longest), formatInterval(p.Within))
	}
	return nil
}
