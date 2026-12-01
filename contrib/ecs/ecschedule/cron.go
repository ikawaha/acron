// Package ecschedule turns the scheduled tasks of ecschedule
// (https://github.com/Songmu/ecschedule), which EventBridge runs on ECS,
// into job files of acron that start the same tasks with acron-ecs run.
package ecschedule

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/ikawaha/acron/internal/schedule"
)

// Cron is a schedule of acron: a cron expression of 5 fields and its time
// zone.
type Cron struct {
	Expr     string
	Timezone string
}

var awsCron = regexp.MustCompile(`\Acron\(([^)]+)\)\z`)

// ConvertCron turns a schedule expression of EventBridge, cron(minutes hours
// day-of-month month day-of-week year) evaluated in UTC, into a cron of acron
// that starts at the same times:
//
//   - the year goes, which must be * (or ?)
//   - the days of the week go from 1-7 (SUN=1) to 0-6 (SUN=0); names stay
//   - a range past its end, such as hours 21-13, becomes two (21-23,0-13)
//   - the time zone is UTC
//
// The last day of the month (L) has no cron of acron. Where all its hours
// are 15 or later in UTC, the time falls on the 1st of the next month in
// Japan (UTC+9, no daylight saving time): it becomes that, in Asia/Tokyo.
// Other uses of L, W and # cannot be converted, nor rate(...) schedules.
func ConvertCron(expression string) (Cron, error) {
	m := awsCron.FindStringSubmatch(strings.TrimSpace(expression))
	if m == nil {
		return Cron{}, fmt.Errorf("%q: only cron(...) schedules are converted", expression)
	}
	f := strings.Fields(m[1])
	if len(f) != 6 {
		return Cron{}, fmt.Errorf("%q: %d fields, want 6", expression, len(f))
	}
	minute, hour, dom, month, dow, year := f[0], f[1], f[2], f[3], f[4], f[5]
	if year != "*" && year != "?" {
		return Cron{}, fmt.Errorf("%q: a year (%s) has no cron of acron", expression, year)
	}
	if strings.ContainsAny(dow, "L#") || strings.Contains(dom, "W") {
		return Cron{}, fmt.Errorf("%q: L, W and # in the days of the week or W in the days of the month cannot be converted", expression)
	}
	var err error
	bounds := []struct {
		field    *string
		min, max int
	}{{&minute, 0, 59}, {&hour, 0, 23}, {&month, 1, 12}, {&dow, 1, 7}}
	for _, b := range bounds {
		if *b.field, err = splitWrap(*b.field, b.min, b.max); err != nil {
			return Cron{}, fmt.Errorf("%q: %w", expression, err)
		}
	}
	if dow != "?" && dow != "*" {
		if dow, err = shiftWeekdays(dow); err != nil {
			return Cron{}, fmt.Errorf("%q: %w", expression, err)
		}
	}
	c := Cron{Timezone: "UTC"}
	if dom == "L" {
		if c, err = lastDayInTokyo(minute, hour, month, dow); err != nil {
			return Cron{}, fmt.Errorf("%q: %w", expression, err)
		}
	} else {
		if strings.Contains(dom, "L") {
			return Cron{}, fmt.Errorf("%q: L with other days of the month cannot be converted", expression)
		}
		if dom, err = splitWrap(dom, 1, 31); err != nil {
			return Cron{}, fmt.Errorf("%q: %w", expression, err)
		}
		c.Expr = strings.Join([]string{minute, hour, dom, month, dow}, " ")
	}
	if _, err := schedule.Normalize(schedule.Spec{Type: schedule.Cron, Expr: c.Expr, Timezone: c.Timezone}); err != nil {
		return Cron{}, fmt.Errorf("%q: the converted %q is not a cron of acron: %w", expression, c.Expr, err)
	}
	return c, nil
}

// lastDayInTokyo is the last day of every month at hours (UTC), as the 1st
// of every month in Asia/Tokyo, when every hour is 15 or later.
func lastDayInTokyo(minute, hour, month, dow string) (Cron, error) {
	if month != "*" || (dow != "?" && dow != "*") {
		return Cron{}, fmt.Errorf("L with months or days of the week cannot be converted")
	}
	hours, err := listOf(hour, 0, 23)
	if err != nil {
		return Cron{}, err
	}
	var jst []string
	for _, h := range hours {
		if h < 15 {
			return Cron{}, fmt.Errorf("L at %d:00 UTC is still the last day in Japan: it cannot be converted", h)
		}
		jst = append(jst, strconv.Itoa(h-15))
	}
	return Cron{Expr: strings.Join([]string{minute, strings.Join(jst, ","), "1", "*", "*"}, " "), Timezone: "Asia/Tokyo"}, nil
}

// listOf lists the values of a field of numbers, lists and ranges (no steps).
func listOf(field string, min, max int) ([]int, error) {
	var out []int
	for _, part := range strings.Split(field, ",") {
		a, b, isRange := strings.Cut(part, "-")
		x, err := strconv.Atoi(a)
		if err != nil {
			return nil, fmt.Errorf("%q: only numbers, lists and ranges", field)
		}
		y := x
		if isRange {
			if y, err = strconv.Atoi(b); err != nil {
				return nil, fmt.Errorf("%q: only numbers, lists and ranges", field)
			}
		}
		if x < min || y > max || x > y {
			return nil, fmt.Errorf("%q: out of %d-%d", field, min, max)
		}
		for v := x; v <= y; v++ {
			out = append(out, v)
		}
	}
	return out, nil
}

// splitWrap writes each range N-P of field with N > P, which EventBridge
// takes as going past max back to min, as N-max,min-P.
func splitWrap(field string, min, max int) (string, error) {
	parts := strings.Split(field, ",")
	var out []string
	for _, part := range parts {
		rng, _, hasStep := strings.Cut(part, "/")
		a, b, isRange := strings.Cut(rng, "-")
		x, err1 := strconv.Atoi(a)
		y, err2 := strconv.Atoi(b)
		if !isRange || err1 != nil || err2 != nil || x <= y {
			out = append(out, part)
			continue
		}
		if hasStep {
			return "", fmt.Errorf("a step on a range past its end (%s) cannot be converted", part)
		}
		out = append(out, span(x, max), span(min, y))
	}
	return strings.Join(out, ","), nil
}

// span writes the range a-b of a field, or a alone when it is one value
// (23 rather than 23-23).
func span(a, b int) string {
	if a == b {
		return strconv.Itoa(a)
	}
	return fmt.Sprintf("%d-%d", a, b)
}

// shiftWeekdays turns the numbers of the days of the week from 1-7 (SUN=1)
// into 0-6 (SUN=0), in numbers, lists, ranges and steps (a step is not a day).
func shiftWeekdays(field string) (string, error) {
	var out []string
	for _, part := range strings.Split(field, ",") {
		rng, step, hasStep := strings.Cut(part, "/")
		var days []string
		for _, d := range strings.Split(rng, "-") {
			if d == "*" {
				days = append(days, d)
				continue
			}
			n, err := strconv.Atoi(d)
			if err != nil {
				days = append(days, d) // a name, such as MON
				continue
			}
			if n < 1 || n > 7 {
				return "", fmt.Errorf("day of the week %d: EventBridge numbers them 1-7", n)
			}
			days = append(days, strconv.Itoa(n-1))
		}
		p := strings.Join(days, "-")
		if hasStep {
			p += "/" + step
		}
		out = append(out, p)
	}
	return strings.Join(out, ","), nil
}
