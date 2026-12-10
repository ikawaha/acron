package service

import (
	"context"
	"fmt"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/store"
)

// Job states, as in the design.
const (
	stateRunning = "running"
	stateQueued  = "queued"
	stateBlocked = "blocked"
	statePaused  = "paused"
	stateFailing = "failing"
	stateOverdue = "overdue"
	stateStopped = "stopped"
	stateOK      = "ok"
	stateIdle    = "idle"
	stateDone    = "done"
)

// toJob describes a job with its latest run and the error of its file, if
// ferrs (by job name) has one.
// toJob shows a job with its latest run (not skipped or queued), last, and
// what its runs tell of it, sum. Its state comes from last, or from settled,
// its latest run not aborted, when the daemon aborted last (see stateRun).
//
// groups is the defined groups, by name, to tell of a group in which the job
// never starts; nil reads them.
func (s *Service) toJob(j *store.Job, last, settled *store.Run, sum *store.RunSummary, ferrs map[string]store.FileError, groups map[string]*store.Group) *genjobs.Job {
	if sum == nil {
		sum = &store.RunSummary{}
	}
	stateRun := s.stateRun(j, last, settled)
	res := &genjobs.Job{
		Name:                j.Name,
		Description:         optional(j.Description),
		Schedule:            toSchedule(j.Schedule),
		ScheduleText:        scheduleText(j, s.lang),
		ScheduleSource:      optional(j.ScheduleSource),
		Kind:                j.Kind,
		Prompt:              optional(j.Prompt),
		Command:             optional(j.Command),
		Workdir:             j.Workdir,
		AllowedTools:        j.AllowedTools,
		DisallowedTools:     j.DisallowedTools,
		Tools:               j.Tools,
		PermissionMode:      optional(j.PermissionMode),
		Model:               optional(j.Model),
		TimeoutMinutes:      j.TimeoutSec / 60,
		CatchUp:             j.CatchUp,
		Groups:              j.Groups,
		Tags:                j.Tags,
		Weight:              max(j.Weight, 1),
		Enabled:             j.Enabled,
		State:               s.state(j, stateRun, false),
		RecentRuns:          make([]*genjobs.Run, 0, len(sum.Recent)),
		ConsecutiveFailures: sum.Failures,
		CreatedAt:           formatTime(j.CreatedAt),
		UpdatedAt:           formatTime(j.UpdatedAt),
		Version:             j.FileHash,
	}
	if j.Enabled && j.NextRunAt != nil {
		t := formatTime(*j.NextRunAt)
		res.NextRunAt = &t
		res.NextRuns = []string{t}
		// The next run may be late (catch-up) or moved by hand; the ones
		// after it follow the schedule.
		if more, err := j.NextN(*j.NextRunAt, 2); err == nil {
			for _, m := range more {
				res.NextRuns = append(res.NextRuns, formatTime(m))
			}
		}
	}
	if j.Schedule.IsWithin() && j.Enabled {
		if plan, err := scheduler.PlanWithin(context.Background(), s.store, j); err == nil {
			t := formatTime(plan.Deadline)
			res.Deadline = &t
			res.State = s.state(j, stateRun, !s.now().Before(plan.Deadline))
		}
	}
	if w, ok := s.sched.Queued(j.ID); ok {
		if text := w.Text(s.lang); text != "" {
			res.QueueReason = &text
		}
		res.QueueWait = toQueueWait(w)
		if !w.Deadline.IsZero() {
			t := formatTime(w.Deadline)
			res.QueueDeadline = &t
		}
	}
	if j.MaxWait > 0 {
		v := catalog.FormatDuration(j.MaxWait)
		res.MaxWait = &v
	}
	for _, r := range sum.Recent {
		res.RecentRuns = append(res.RecentRuns, s.toRun(r))
	}
	if sum.LastSuccess != nil {
		res.LastSuccess = s.toRun(sum.LastSuccess)
	}
	if j.History > 0 {
		res.History = &j.History // absent for the default of acron, in status
	}
	if j.HistoryDays > 0 {
		res.HistoryDays = &j.HistoryDays
	}
	if j.Kind == store.KindPrompt {
		def := j.Tools == nil
		res.DefaultTools = &def
	}
	notifies := !j.Quiet
	res.Notify = &notifies
	if j.NotifyCommand != "" {
		res.NotifyCommand = &j.NotifyCommand
	}
	res.NotifyOn = j.NotifyOn
	res.Retry = toRetry(j.Retry)
	res.Blackout = j.Blackout
	res.Check = toCheck(j.Check)
	res.Sandbox = toSandbox(j.Sandbox)
	res.OnDenied = optional(j.OnDenied)
	if groups == nil && len(j.Groups) > 0 {
		groups = s.groupsByName(context.Background())
	}
	res.Warnings = append(warningsOf(j, s.lang), groupWarnings(j, groups, s.lang)...)
	res.Interruptible = &j.Interruptible
	grace := catalog.FormatDuration(j.Grace())
	res.StopGrace = &grace
	if j.Spread > 0 {
		spread := catalog.FormatDuration(j.Spread)
		res.Spread = &spread
	}
	if last != nil {
		res.LastRun = s.toRun(last)
	}
	if e, ok := ferrs[j.Name]; ok {
		res.FileError = &e.Error
	}
	res.Acknowledged = acknowledged(j, stateRun, res.State)
	return res
}

// stateRun is the run the state of a job follows: its latest run, last; but
// for a run the daemon aborted (it stopped while the run ran), which tells
// nothing of the job, its latest run before, settled (nil when no other ran:
// the job is idle). A once job whose time passed follows its aborted run: it
// does not run again, and its work was cut off, which is to see to.
func (s *Service) stateRun(j *store.Job, last, settled *store.Run) *store.Run {
	if last == nil || last.Status != store.StatusAborted || (!j.Enabled && s.oncePassed(j)) {
		return last
	}
	return settled
}

// state sums up a job from its latest run, last (as stateRun tells it): the
// runs before show in its recent runs and last success.
// The state of a job with a within schedule is overdue past its deadline,
// whatever its latest run, unless it runs or is paused: a run that waits
// past the deadline is overdue too, as the job does not keep its deadline.
// A job whose run cannot start (its group is not defined, or it takes more
// slots than the group has) is blocked, before all but running.
func (s *Service) state(j *store.Job, last *store.Run, overdue bool) string {
	if s.sched.IsRunning(j.ID) {
		return stateRunning
	}
	if w, ok := s.sched.Queued(j.ID); ok {
		switch {
		case w.Blocked():
			return stateBlocked
		case overdue && j.Enabled:
			return stateOverdue
		}
		return stateQueued
	}
	switch {
	case !j.Enabled && last != nil && s.oncePassed(j):
		// A once job after its time: done when the latest run (on schedule,
		// or a manual run again) succeeded.
		switch last.Status {
		case store.StatusSuccess:
			return stateDone
		case store.StatusStopped:
			return stateStopped
		}
		return stateFailing
	case !j.Enabled:
		return statePaused
	case overdue:
		return stateOverdue
	case last == nil:
		return stateIdle
	}
	switch last.Status {
	case store.StatusFailed, store.StatusTimeout, store.StatusDenied, store.StatusAborted:
		return stateFailing
	case store.StatusStopped:
		return stateStopped
	}
	return stateOK
}

func (s *Service) toRun(r *store.Run) *genjobs.Run {
	res := &genjobs.Run{
		ID:          r.ID,
		Trigger:     r.Trigger,
		Status:      r.Status,
		StartedAt:   formatTime(r.StartedAt),
		DurationSec: int64(r.Duration(s.now()).Seconds()),
		ExitCode:    r.ExitCode,
		Error:       optional(r.Error),
	}
	if r.FinishedAt != nil {
		t := formatTime(*r.FinishedAt)
		res.FinishedAt = &t
	}
	if r.QueuedAt != nil {
		t := formatTime(*r.QueuedAt)
		res.QueuedAt = &t
	}
	res.Attempt = max(r.Attempt, 1)
	res.InputSaved = r.Input != nil
	if r.OutputTruncated {
		res.OutputTruncated = &r.OutputTruncated
	}
	if r.OutputPruned {
		res.OutputPruned = &r.OutputPruned
	}
	if r.Missed > 0 {
		res.Missed = &r.Missed
		if r.MissedSince != nil {
			t := formatTime(*r.MissedSince)
			res.MissedSince = &t
		}
	}
	if r.Input != nil && r.Input.CheckCommand != "" && r.Status != store.StatusQueued {
		n := len(r.Input.Items)
		res.Items = &n
	}
	if r.RerunOf != 0 {
		res.RerunOf = &r.RerunOf
	}
	if r.RetryOf != 0 {
		res.RetryOf = &r.RetryOf
	}
	if r.NotBefore != nil && r.Status == store.StatusQueued {
		t := formatTime(*r.NotBefore)
		res.NotBefore = &t
	}
	res.ErrorKind = optional(r.ErrorKind)
	res.CostUsd = r.CostUSD
	if r.Turns > 0 {
		res.NumTurns = &r.Turns
	}
	res.DeniedTools = r.DeniedTools
	res.DeniedCalls = r.DeniedCalls
	if r.ToolCalls > 0 {
		res.ToolCalls = &r.ToolCalls
	}
	if r.FailedToolCalls > 0 {
		res.FailedToolCalls = &r.FailedToolCalls
	}
	return res
}

func formatTime(t time.Time) string { return t.Local().Format(time.RFC3339) }

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *Service) isQueued(jobID int64) bool {
	_, ok := s.sched.Queued(jobID)
	return ok
}

// oncePassed reports whether a job runs once and its time has passed.
func (s *Service) oncePassed(j *store.Job) bool {
	if !j.Schedule.IsOnce() {
		return false
	}
	next, err := j.Next(s.now())
	return err == nil && next == nil
}

// toSchedule describes a schedule to clients.
func toSchedule(sp schedule.Spec) *genjobs.Schedule {
	res := &genjobs.Schedule{
		Type:     sp.Type,
		Interval: optional(sp.Interval),
		At:       sp.At,
		Days:     sp.Days,
		Expr:     optional(sp.Expr),
		Timezone: optional(sp.Timezone),

		Within:      optional(sp.Within),
		MinInterval: optional(sp.MinInterval),
		Anchor:      optional(sp.Anchor),
		RetryAfter:  optional(sp.RetryAfter),
	}
	if sp.Day != 0 {
		res.Day = &sp.Day
	}
	return res
}

// fromSchedule reads a schedule from a client. It is normalized when the job
// is validated.
func fromSchedule(p *genjobs.Schedule) schedule.Spec {
	sp := schedule.Spec{
		Type:     p.Type,
		Interval: deref(p.Interval),
		At:       p.At,
		Days:     p.Days,
		Expr:     deref(p.Expr),
		Timezone: deref(p.Timezone),

		Within:      deref(p.Within),
		MinInterval: deref(p.MinInterval),
		Anchor:      deref(p.Anchor),
		RetryAfter:  deref(p.RetryAfter),
	}
	if p.Day != nil {
		sp.Day = *p.Day
	}
	return sp
}

// toRetry describes the retry of a job, with its defaults filled in.
func toRetry(r *store.Retry) *genjobs.Retry {
	if r == nil {
		return nil
	}
	backoff := catalog.FormatDuration(r.Backoff)
	return &genjobs.Retry{MaxAttempts: &r.MaxAttempts, Backoff: &backoff, On: r.On}
}

// fromRetry reads a retry from a client; the job checks it and fills in
// the defaults.
func fromRetry(p *genjobs.Retry) (*store.Retry, error) {
	if p == nil {
		return nil, nil
	}
	r := &store.Retry{On: p.On}
	if p.MaxAttempts != nil {
		r.MaxAttempts = *p.MaxAttempts
	}
	if p.Backoff != nil && *p.Backoff != "" {
		d, err := time.ParseDuration(*p.Backoff)
		if err != nil {
			return nil, fmt.Errorf("retry.backoff %q: write it as a duration such as 1m or 30s", *p.Backoff)
		}
		r.Backoff = d
	}
	return r, nil
}

// toInput describes what a run gave its process; nil when it was not saved.
func toInput(in *store.Input) *genjobs.RunInput {
	if in == nil {
		return nil
	}
	res := &genjobs.RunInput{
		Kind: in.Kind, Prompt: optional(in.Prompt), Command: optional(in.Command), Workdir: in.Workdir,
		AllowedTools: in.AllowedTools, DisallowedTools: in.DisallowedTools, Tools: in.Tools,
		PermissionMode: optional(in.PermissionMode), Model: optional(in.Model), TimeoutMinutes: in.TimeoutSec / 60,
		CheckCommand: optional(in.CheckCommand), Sandbox: toSandbox(in.Sandbox),
	}
	for _, it := range in.Items {
		res.Items = append(res.Items, it.Line)
	}
	if in.Kind == store.KindPrompt {
		def := in.Tools == nil
		res.DefaultTools = &def
	}
	return res
}

// groupsByName returns the defined groups, by name; none when they cannot be read.
func (s *Service) groupsByName(ctx context.Context) map[string]*store.Group {
	m := map[string]*store.Group{}
	gs, err := s.store.ListGroups(ctx)
	if err != nil {
		return m
	}
	for _, g := range gs {
		m[g.Name] = g
	}
	return m
}

// scheduleText is the schedule of a job in words, with how far its runs come
// after the times of its schedule, if they do.
func scheduleText(j *store.Job, lang string) string {
	text := schedule.Text(j.Schedule, lang)
	if j.Spread <= 0 {
		return text
	}
	off := int(j.Offset() / time.Minute)
	if lang == "ja" {
		return fmt.Sprintf("%s（%d 分あと。spread %s）", text, off, catalog.FormatDuration(j.Spread))
	}
	return fmt.Sprintf("%s (%dm later; spread %s)", text, off, catalog.FormatDuration(j.Spread))
}
