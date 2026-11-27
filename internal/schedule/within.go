package schedule

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Defaults and limits of a within schedule.
const (
	DefaultRetryAfter = 5 * time.Minute
	maxWithin         = 7 * 24 * time.Hour
)

// WithinParams are the times of a within schedule, with the defaults filled in.
type WithinParams struct {
	Within      time.Duration // the next run is due this long after the anchor
	MinInterval time.Duration // and is not queued before this long after it
	Anchor      string        // AnchorSuccess or AnchorStart
	RetryAfter  time.Duration // a run that failed is run again this long after it ended
}

// WithinParams reads the times of a normalized within schedule.
func (s Spec) WithinParams() (WithinParams, error) {
	if !s.IsWithin() {
		return WithinParams{}, fmt.Errorf("a %s schedule is not a within schedule", s.Type)
	}
	w, err := parseSpan("within", s.Within, time.Minute, maxWithin)
	if err != nil {
		return WithinParams{}, err
	}
	p := WithinParams{Within: w, MinInterval: w / 2, Anchor: AnchorSuccess, RetryAfter: min(DefaultRetryAfter, w)}
	if s.MinInterval != "" {
		if p.MinInterval, err = parseSpan("min_interval", s.MinInterval, time.Minute, w); err != nil {
			return WithinParams{}, err
		}
	}
	if s.RetryAfter != "" {
		if p.RetryAfter, err = parseSpan("retry_after", s.RetryAfter, time.Minute, w); err != nil {
			return WithinParams{}, err
		}
	}
	switch s.Anchor {
	case "", AnchorSuccess:
	case AnchorStart:
		p.Anchor = AnchorStart
	default:
		return WithinParams{}, fmt.Errorf("anchor %q: use success (the end of the last success) or start (the start of the last run)", s.Anchor)
	}
	return p, nil
}

// parseSpan reads a duration of whole minutes from lo to hi.
func parseSpan(name, v string, lo, hi time.Duration) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil || d < lo || d > hi || d%time.Minute != 0 {
		return 0, fmt.Errorf("%s %q: give whole minutes from %s to %s, such as 30m or 1h", name, v, formatInterval(lo), formatInterval(hi))
	}
	return d, nil
}

// normalizeWithin checks the fields of a within schedule and writes them in
// canonical form into out: durations as 30m or 1h30m, the default anchor
// left out.
func normalizeWithin(s Spec, out *Spec) error {
	if strings.TrimSpace(s.Within) == "" {
		return errors.New("a within schedule needs within, such as 1h: the next run is due that long after the last success")
	}
	if out.Timezone != "" {
		return errors.New("a within schedule does not take timezone: its times follow its runs, not the clock")
	}
	out.Within, out.MinInterval, out.RetryAfter = s.Within, s.MinInterval, s.RetryAfter
	out.Anchor = strings.TrimSpace(s.Anchor)
	p, err := out.WithinParams()
	if err != nil {
		return err
	}
	out.Within = formatInterval(p.Within)
	if s.MinInterval != "" {
		out.MinInterval = formatInterval(p.MinInterval)
	}
	if s.RetryAfter != "" {
		out.RetryAfter = formatInterval(p.RetryAfter)
	}
	if p.Anchor == AnchorSuccess {
		out.Anchor = ""
	}
	return nil
}

// Result is a run that ended, as the plan of a within schedule sees it: one
// that succeeded or failed. Runs that were stopped, aborted or skipped did
// not do their work, and are left out.
type Result struct {
	Start, End time.Time
	Success    bool
	// Retry tells, of a failure, whether another run may fix it: not when a
	// tool was denied or the failure was permanent.
	Retry bool
}

// Plan is when a job of a within schedule runs next.
type Plan struct {
	// Next is when its next run is queued; zero for now.
	Next time.Time
	// Deadline is when the next run is due: past it, the job is overdue.
	Deadline time.Time
}

// PlanWithin tells when a job of a within schedule runs next, from its runs
// that ended (results, the latest first; they need not go back further than
// the latest success) and the end of its latest success (nil for none). A job
// that has not run counts from created, but its first run is queued at once.
//
// After a failure that another run may fix, the next run is queued
// RetryAfter after it, and the wait doubles with each failure past the time
// the job should have succeeded by, up to Within. After one that it may not,
// the next run waits Within.
func (s Spec) PlanWithin(created time.Time, results []Result, lastSuccess *time.Time) (Plan, error) {
	p, err := s.WithinParams()
	if err != nil {
		return Plan{}, err
	}
	// The latest success may be older than the results.
	since := created
	if lastSuccess != nil {
		since = *lastSuccess
	}
	var plan Plan
	switch {
	case p.Anchor == AnchorSuccess && lastSuccess != nil:
		plan = Plan{Next: lastSuccess.Add(p.MinInterval), Deadline: lastSuccess.Add(p.Within)}
	case p.Anchor == AnchorStart && len(results) > 0:
		plan = Plan{Next: results[0].Start.Add(p.MinInterval), Deadline: results[0].Start.Add(p.Within)}
	default:
		plan = Plan{Deadline: since.Add(p.Within)} // not run yet: now
	}
	if len(results) == 0 || results[0].Success {
		return plan, nil
	}
	last := results[0]
	if !last.Retry {
		plan.Next = last.End.Add(p.Within)
		return plan, nil
	}
	// Failures in a row past the time the job should have succeeded by.
	due := since.Add(p.Within)
	late := 0
	for _, r := range results {
		if r.Success || r.Start.Before(due) {
			break
		}
		late++
	}
	wait := p.RetryAfter
	for i := 1; i < late && wait < p.Within; i++ {
		wait *= 2
	}
	plan.Next = last.End.Add(min(wait, p.Within))
	return plan, nil
}
