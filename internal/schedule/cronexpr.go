package schedule

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// cronSchedule computes the run times of a schedule.
type cronSchedule interface {
	// Next returns the first run time strictly after t, or the zero time
	// when there is none.
	Next(t time.Time) time.Time
}

// The expressions and the run times are the same as those of
// github.com/robfig/cron/v3 (ParseStandard), which acron used before: job
// files written for it keep their times. cronexpr_test.go compares the two.

// field is the range of values of a field of a cron expression, with the
// names it takes.
type field struct {
	name     string
	min, max uint
	names    map[string]uint
}

var (
	minuteField = field{"minute", 0, 59, nil}
	hourField   = field{"hour", 0, 23, nil}
	domField    = field{"day of month", 1, 31, nil}
	monthField  = field{"month", 1, 12, map[string]uint{
		"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
		"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	}}
	dowField = field{"day of week", 0, 6, map[string]uint{
		"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
	}}
)

// anyBit marks a field written as * or ?. A day of month and a day of week
// both without it match a day when either matches; otherwise both must.
const anyBit = 1 << 63

// parseCron reads a cron expression: 5 fields (minute, hour, day of month,
// month, day of week) or a descriptor (@yearly, @annually, @monthly,
// @weekly, @daily, @midnight, @hourly, @every <duration>). Its times are in
// loc; time.Local means the location of the time given to Next.
func parseCron(expr string, loc *time.Location) (cronSchedule, error) {
	if expr == "" {
		return nil, errors.New("empty expression")
	}
	if strings.HasPrefix(expr, "@") {
		return parseDescriptor(expr, loc)
	}
	fs := strings.Fields(expr)
	if len(fs) != 5 {
		return nil, fmt.Errorf("expected 5 fields (minute hour day-of-month month day-of-week), found %d", len(fs))
	}
	s := &specSchedule{loc: loc}
	for i, f := range []struct {
		dst *uint64
		f   field
	}{{&s.minute, minuteField}, {&s.hour, hourField}, {&s.dom, domField}, {&s.month, monthField}, {&s.dow, dowField}} {
		bits, err := parseField(fs[i], f.f)
		if err != nil {
			return nil, err
		}
		*f.dst = bits
	}
	return s, nil
}

func parseDescriptor(expr string, loc *time.Location) (cronSchedule, error) {
	all := func(f field) uint64 { return bitRange(f.min, f.max, 1) | anyBit }
	s := &specSchedule{minute: 1, hour: 1, dom: all(domField), month: all(monthField), dow: all(dowField), loc: loc}
	switch expr {
	case "@yearly", "@annually":
		s.dom, s.month = 1<<1, 1<<1
	case "@monthly":
		s.dom = 1 << 1
	case "@weekly":
		s.dow = 1 << 0
	case "@daily", "@midnight":
	case "@hourly":
		s.hour = all(hourField)
	default:
		v, ok := strings.CutPrefix(expr, "@every ")
		if !ok {
			return nil, fmt.Errorf("unknown descriptor %s", expr)
		}
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("duration of %s: %w", expr, err)
		}
		// Whole seconds, at least one.
		d = max(d, time.Second)
		return delaySchedule{d: d - d%time.Second}, nil
	}
	return s, nil
}

// parseField reads a field: ranges separated by commas.
func parseField(v string, f field) (uint64, error) {
	var bits uint64
	for _, r := range strings.FieldsFunc(v, func(c rune) bool { return c == ',' }) {
		b, err := parseRange(r, f)
		if err != nil {
			return 0, err
		}
		bits |= b
	}
	return bits, nil
}

// parseRange reads one range: *, ?, a value, or a-b, any of them with /step.
// A value with a step, a/n, runs from a to the end of the field.
func parseRange(v string, f field) (uint64, error) {
	rng, stepText, hasStep := strings.Cut(v, "/")
	if hasStep && strings.Contains(stepText, "/") {
		return 0, fmt.Errorf("%s %q: too many slashes", f.name, v)
	}
	lo, hi, isRange := strings.Cut(rng, "-")
	var start, end uint
	var extra uint64
	if lo == "*" || lo == "?" {
		start, end, extra = f.min, f.max, anyBit
	} else {
		if isRange && strings.Contains(hi, "-") {
			return 0, fmt.Errorf("%s %q: too many hyphens", f.name, v)
		}
		var err error
		if start, err = parseValue(lo, f); err != nil {
			return 0, err
		}
		end = start
		if isRange {
			if end, err = parseValue(hi, f); err != nil {
				return 0, err
			}
		}
	}
	step := uint(1)
	if hasStep {
		var err error
		if step, err = parseNumber(stepText, f); err != nil {
			return 0, err
		}
		if !isRange {
			end = f.max
		}
		if step > 1 {
			extra = 0
		}
	}
	switch {
	case start < f.min:
		return 0, fmt.Errorf("%s %q: %d is below %d", f.name, v, start, f.min)
	case end > f.max:
		return 0, fmt.Errorf("%s %q: %d is above %d", f.name, v, end, f.max)
	case start > end:
		return 0, fmt.Errorf("%s %q: the range begins after it ends", f.name, v)
	case step == 0:
		return 0, fmt.Errorf("%s %q: the step must be positive", f.name, v)
	}
	return bitRange(start, end, step) | extra, nil
}

// parseValue reads a number, or a name of the field (jan, mon, ...).
func parseValue(v string, f field) (uint, error) {
	if n, ok := f.names[strings.ToLower(v)]; ok {
		return n, nil
	}
	return parseNumber(v, f)
}

func parseNumber(v string, f field) (uint, error) {
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s: %q is not a number from %d to %d", f.name, v, f.min, f.max)
	}
	return uint(n), nil
}

// bitRange sets the bits from lo to hi, every step.
func bitRange(lo, hi, step uint) uint64 {
	var bits uint64
	for i := lo; i <= hi; i += step {
		bits |= 1 << i
	}
	return bits
}

// specSchedule runs at the minutes whose fields have their bits set.
type specSchedule struct {
	minute, hour, dom, month, dow uint64
	loc                           *time.Location
}

// Next searches the fields from the month down. When a field does not match,
// it moves to the start of the next value of that field and searches again
// from the month. It gives up after five years (for Feb 30 and the like).
func (s *specSchedule) Next(t time.Time) time.Time {
	orig := t.Location()
	loc := s.loc
	if loc == time.Local {
		loc = orig
	} else {
		t = t.In(loc)
	}

	// From the next second; the second must then be 0.
	t = t.Add(time.Second - time.Duration(t.Nanosecond()))
	moved := false // whether t was moved to the start of a field
	limit := t.Year() + 5

retry:
	if t.Year() > limit {
		return time.Time{}
	}
	for 1<<uint(t.Month())&s.month == 0 {
		if !moved {
			moved = true
			t = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc)
		}
		t = t.AddDate(0, 1, 0)
		if t.Month() == time.January {
			goto retry
		}
	}
	for !s.dayMatches(t) {
		if !moved {
			moved = true
			t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
		}
		t = t.AddDate(0, 0, 1)
		// Where a change of daylight saving time skips midnight, the day
		// begins at 1:00 or ends at 23:00: move to the start of the day.
		if h := t.Hour(); h != 0 {
			if h > 12 {
				t = t.Add(time.Duration(24-h) * time.Hour)
			} else {
				t = t.Add(-time.Duration(h) * time.Hour)
			}
		}
		if t.Day() == 1 {
			goto retry
		}
	}
	for 1<<uint(t.Hour())&s.hour == 0 {
		if !moved {
			moved = true
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc)
		}
		t = t.Add(time.Hour)
		if t.Hour() == 0 {
			goto retry
		}
	}
	for 1<<uint(t.Minute())&s.minute == 0 {
		if !moved {
			moved = true
			t = t.Truncate(time.Minute)
		}
		t = t.Add(time.Minute)
		if t.Minute() == 0 {
			goto retry
		}
	}
	for t.Second() != 0 {
		if !moved {
			moved = true
			t = t.Truncate(time.Second)
		}
		t = t.Add(time.Second)
		if t.Second() == 0 {
			goto retry
		}
	}
	return t.In(orig)
}

func (s *specSchedule) dayMatches(t time.Time) bool {
	dom := 1<<uint(t.Day())&s.dom != 0
	dow := 1<<uint(t.Weekday())&s.dow != 0
	if s.dom&anyBit != 0 || s.dow&anyBit != 0 {
		return dom && dow
	}
	return dom || dow
}

// delaySchedule runs d after the time it is asked about, on the second.
type delaySchedule struct{ d time.Duration }

func (s delaySchedule) Next(t time.Time) time.Time {
	return t.Add(s.d - time.Duration(t.Nanosecond()))
}
