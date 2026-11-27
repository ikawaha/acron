package schedule

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Parse reads a schedule written as a string and normalizes it. It takes
//
//	every 30m                 every 30 minutes
//	daily 09:00,18:00         every day at 9:00 and 18:00
//	weekdays 09:00            Monday to Friday at 9:00
//	mon,thu 09:00             on Monday and Thursday at 9:00 (also: weekly mon,thu 09:00)
//	monthly 1 10:00           on the 1st of each month at 10:00
//	once 2026-11-27 10:00     one time (also: @once 2026-11-27T10:00)
//	cron 0 9 * * 1-5          a cron expression
//	within 1h                 within an hour of the last success
//	0 9 * * 1-5               a cron expression, or a descriptor such as @hourly
//
// A cron expression that one of the types says the same way, such as
// "0 9 * * *" (daily 09:00), is read as that type, so that it is shown in
// words. Others stay cron. A leading CRON_TZ=<zone> sets the time zone.
func Parse(v string) (Spec, error) {
	v = strings.TrimSpace(v)
	var tz string
	for _, p := range []string{"CRON_TZ=", "TZ="} {
		if rest, ok := strings.CutPrefix(v, p); ok {
			tz, v, _ = strings.Cut(rest, " ")
			v = strings.TrimSpace(v)
		}
	}
	s, err := parseString(v)
	if err != nil {
		return Spec{}, err
	}
	s.Timezone = tz
	return Normalize(s)
}

func parseString(v string) (Spec, error) {
	if v == "" {
		return Spec{}, fmt.Errorf("the schedule is empty")
	}
	f := strings.Fields(v)
	word, args := strings.ToLower(f[0]), f[1:]
	switch word {
	case "@once", Once:
		return Spec{Type: Once, At: []string{strings.Join(args, " ")}}, nil
	case Every:
		if len(args) != 1 {
			return Spec{}, fmt.Errorf("schedule %q: write every <interval>, such as every 30m", v)
		}
		return Spec{Type: Every, Interval: args[0]}, nil
	case Daily, Weekdays:
		if len(args) != 1 {
			return Spec{}, fmt.Errorf("schedule %q: write %s <HH:MM>[,<HH:MM>...]", v, word)
		}
		return Spec{Type: word, At: splitList(args[0])}, nil
	case Weekly:
		if len(args) != 2 {
			return Spec{}, fmt.Errorf("schedule %q: write weekly <days> <HH:MM>[,<HH:MM>...], such as weekly mon,thu 09:00", v)
		}
		return Spec{Type: Weekly, Days: splitList(args[0]), At: splitList(args[1])}, nil
	case Monthly:
		if len(args) != 2 {
			return Spec{}, fmt.Errorf("schedule %q: write monthly <day> <HH:MM>[,<HH:MM>...], such as monthly 1 10:00", v)
		}
		day, err := strconv.Atoi(args[0])
		if err != nil {
			return Spec{}, fmt.Errorf("schedule %q: the day of the month is a number, 1 to 31", v)
		}
		return Spec{Type: Monthly, Day: day, At: splitList(args[1])}, nil
	case Cron:
		return Spec{Type: Cron, Expr: strings.Join(args, " ")}, nil
	case Within:
		if len(args) != 1 {
			return Spec{}, fmt.Errorf("schedule %q: write within <duration>, such as within 1h; give min_interval, anchor and retry_after in a mapping", v)
		}
		return Spec{Type: Within, Within: args[0]}, nil
	}
	if len(args) == 1 && dayIndex(splitList(word)[0]) >= 0 {
		return Spec{Type: Weekly, Days: splitList(word), At: splitList(args[0])}, nil
	}
	if s, ok := fromCron(v); ok {
		return s, nil
	}
	return Spec{Type: Cron, Expr: v}, nil
}

func splitList(v string) []string {
	var out []string
	for p := range strings.SplitSeq(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// fromCron reads a cron expression as one of the types when it means exactly
// the same: the same run times.
func fromCron(expr string) (Spec, bool) {
	switch strings.ToLower(expr) {
	case "@hourly":
		return Spec{Type: Every, Interval: "1h"}, true
	case "@daily", "@midnight":
		return Spec{Type: Daily, At: []string{"00:00"}}, true
	case "@weekly":
		return Spec{Type: Weekly, Days: []string{"sun"}, At: []string{"00:00"}}, true
	case "@monthly":
		return Spec{Type: Monthly, Day: 1, At: []string{"00:00"}}, true
	}
	f := strings.Fields(expr)
	if len(f) != 5 {
		return Spec{}, false
	}
	min, hour, dom, month, dow := f[0], f[1], f[2], f[3], f[4]
	if month != "*" {
		return Spec{}, false
	}
	// Every n minutes or hours, aligned to the clock.
	if dom == "*" && dow == "*" {
		if n, ok := stepOf(min, 60); ok && hour == "*" {
			return Spec{Type: Every, Interval: fmt.Sprintf("%dm", n)}, true
		}
		if min == "0" {
			if hour == "*" {
				return Spec{Type: Every, Interval: "1h"}, true
			}
			if n, ok := stepOf(hour, 24); ok {
				return Spec{Type: Every, Interval: fmt.Sprintf("%dh", n)}, true
			}
		}
	}
	// At fixed times of day.
	m, ok := number(min, 0, 59)
	if !ok {
		return Spec{}, false
	}
	var at []string
	for h := range strings.SplitSeq(hour, ",") {
		hh, ok := number(h, 0, 23)
		if !ok {
			return Spec{}, false
		}
		at = append(at, clock{hh, m}.String())
	}
	switch {
	case dom == "*" && dow == "*":
		return Spec{Type: Daily, At: at}, true
	case dom == "*":
		days, ok := cronDays(dow)
		if !ok {
			return Spec{}, false
		}
		switch {
		case len(days) == 7:
			return Spec{Type: Daily, At: at}, true
		case slices.Equal(days, []string{"mon", "tue", "wed", "thu", "fri"}):
			return Spec{Type: Weekdays, At: at}, true
		}
		return Spec{Type: Weekly, Days: days, At: at}, true
	case dow == "*":
		if d, ok := number(dom, 1, 31); ok {
			return Spec{Type: Monthly, Day: d, At: at}, true
		}
	}
	return Spec{}, false
}

// stepOf reads */n (or * for 1) where n divides max.
func stepOf(field string, max int) (int, bool) {
	if field == "*" {
		return 1, max == 60
	}
	s, ok := strings.CutPrefix(field, "*/")
	if !ok {
		return 0, false
	}
	n, ok := number(s, 1, max)
	return n, ok && max%n == 0
}

func number(v string, min, max int) (int, bool) {
	n, err := strconv.Atoi(v)
	if err != nil || n < min || n > max || strconv.Itoa(n) != v {
		return 0, false
	}
	return n, true
}

// cronDays reads the day-of-week field of a cron expression: numbers 0 to 7
// (0 and 7 are Sunday) or names, in lists and ranges. It returns the days in
// the order of the week from Monday.
func cronDays(field string) ([]string, bool) {
	seen := make([]bool, 7)
	day := func(v string) (int, bool) {
		if n, ok := number(v, 0, 7); ok {
			return n % 7, true
		}
		if i := dayIndex(v); i >= 0 && len(v) == 3 {
			return i, true
		}
		return 0, false
	}
	for part := range strings.SplitSeq(field, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, ok := day(lo)
		if !ok {
			return nil, false
		}
		b := a
		if isRange {
			if b, ok = day(hi); !ok {
				return nil, false
			}
			if hi == "7" {
				b = 7
			}
			if b < a {
				return nil, false
			}
		}
		for i := a; i <= b; i++ {
			seen[i%7] = true
		}
	}
	var out []string
	for _, i := range []int{1, 2, 3, 4, 5, 6, 0} {
		if seen[i] {
			out = append(out, DayNames[i])
		}
	}
	return out, true
}

// MustParse is Parse for schedules known to be valid, such as in tests. It
// panics on an error.
func MustParse(v string) Spec {
	s, err := Parse(v)
	if err != nil {
		panic(err)
	}
	return s
}
