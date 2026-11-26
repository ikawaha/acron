package service

import (
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

// Job states, as in the design.
const (
	stateRunning = "running"
	statePaused  = "paused"
	stateFailing = "failing"
	stateOK      = "ok"
	stateIdle    = "idle"
)

func (s *Service) toJob(j *store.Job, last *store.Run) *genjobs.Job {
	res := &genjobs.Job{
		Name:           j.Name,
		Description:    optional(j.Description),
		Schedule:       j.Schedule,
		Kind:           j.Kind,
		Prompt:         optional(j.Prompt),
		Command:        optional(j.Command),
		Workdir:        j.Workdir,
		AllowedTools:   j.AllowedTools,
		PermissionMode: optional(j.PermissionMode),
		Model:          optional(j.Model),
		TimeoutMinutes: j.TimeoutSec / 60,
		CatchUp:        j.CatchUp,
		Enabled:        j.Enabled,
		State:          s.state(j, last),
		CreatedAt:      formatTime(j.CreatedAt),
		UpdatedAt:      formatTime(j.UpdatedAt),
	}
	if j.Enabled && j.NextRunAt != nil {
		t := formatTime(*j.NextRunAt)
		res.NextRunAt = &t
	}
	if last != nil {
		res.LastRun = s.toRun(last)
	}
	return res
}

func (s *Service) state(j *store.Job, last *store.Run) string {
	switch {
	case s.sched.IsRunning(j.ID):
		return stateRunning
	case !j.Enabled:
		return statePaused
	case last == nil:
		return stateIdle
	}
	switch last.Status {
	case store.StatusFailed, store.StatusTimeout, store.StatusAborted:
		return stateFailing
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
	return res
}

func formatTime(t time.Time) string { return t.Local().Format(time.RFC3339) }

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
