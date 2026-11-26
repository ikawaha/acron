package scheduler

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// parser accepts standard 5-field cron expressions and descriptors such as
// @hourly, @daily and @every 1h30m.
var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// oncePrefix starts a schedule that runs only once: "@once 2026-11-27T10:00".
const oncePrefix = "@once "

// OnceLayout is the canonical form of the time of a once schedule, in local time.
const OnceLayout = "2006-01-02T15:04"

// onceLayouts are the accepted forms of the time of a once schedule. The
// ones without a zone are in local time.
var onceLayouts = []string{OnceLayout, "2006-01-02 15:04", time.RFC3339}

// onceSchedule runs once at a time.
type onceSchedule struct{ at time.Time }

// Next returns the time of the run if it is after t, and the zero time
// (no more runs) otherwise.
func (s onceSchedule) Next(t time.Time) time.Time {
	if s.at.After(t) {
		return s.at
	}
	return time.Time{}
}

// IsOnce reports whether a schedule runs only once.
func IsOnce(expr string) bool {
	return strings.HasPrefix(strings.TrimSpace(expr), oncePrefix)
}

// ParseSchedule validates a schedule expression.
func ParseSchedule(expr string) (cron.Schedule, error) {
	if IsOnce(expr) {
		at, err := parseOnce(expr)
		if err != nil {
			return nil, err
		}
		return onceSchedule{at: at}, nil
	}
	s, err := parser.Parse(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid schedule %q: %w", expr, err)
	}
	return s, nil
}

func parseOnce(expr string) (time.Time, error) {
	v := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(expr), strings.TrimSpace(oncePrefix)))
	for _, layout := range onceLayouts {
		if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
			return t.Local(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid schedule %q: write the time of @once as YYYY-MM-DDTHH:MM in local time", expr)
}

// NormalizeSchedule returns the canonical form of a valid schedule: a once
// schedule in local time to the minute, others as they are.
func NormalizeSchedule(expr string) (string, error) {
	expr = strings.TrimSpace(expr)
	if !IsOnce(expr) {
		if _, err := ParseSchedule(expr); err != nil {
			return "", err
		}
		return expr, nil
	}
	at, err := parseOnce(expr)
	if err != nil {
		return "", err
	}
	if at.Second() != 0 || at.Nanosecond() != 0 {
		return "", fmt.Errorf("invalid schedule %q: the time of @once is to the minute", expr)
	}
	return oncePrefix + at.Format(OnceLayout), nil
}

// NextAfter returns the next activation time strictly after t, or nil when
// the schedule has no more runs (a once schedule whose time has passed).
func NextAfter(expr string, t time.Time) (*time.Time, error) {
	s, err := ParseSchedule(expr)
	if err != nil {
		return nil, err
	}
	next := s.Next(t)
	if next.IsZero() {
		return nil, nil
	}
	return &next, nil
}
