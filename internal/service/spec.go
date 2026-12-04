package service

import (
	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/store"
)

// SpecOf is the job j, such as one read from a file with catalog.Decode, as
// Create takes it: Create makes the same job of it.
func SpecOf(j *store.Job, paused bool) *genjobs.JobSpec {
	p := &genjobs.JobSpec{
		Name:            j.Name,
		Description:     optional(j.Description),
		Schedule:        toSchedule(j.Schedule),
		Kind:            j.Kind,
		Prompt:          optional(j.Prompt),
		Command:         optional(j.Command),
		Workdir:         j.Workdir,
		AllowedTools:    j.AllowedTools,
		DisallowedTools: j.DisallowedTools,
		Tools:           j.Tools,
		PermissionMode:  optional(j.PermissionMode),
		Model:           optional(j.Model),
		Groups:          j.Groups,
		Tags:            j.Tags,
		NotifyCommand:   optional(j.NotifyCommand),
		NotifyOn:        j.NotifyOn,
		Retry:           toRetry(j.Retry),
		Blackout:        j.Blackout,
		Check:           toCheck(j.Check),
		Sandbox:         toSandbox(j.Sandbox),
		OnDenied:        optional(j.OnDenied),
		TimeoutMinutes:  j.TimeoutSec / 60,
		CatchUp:         j.CatchUp,
		Weight:          max(j.Weight, 1),
		Paused:          paused,
	}
	if p.CatchUp == "" {
		p.CatchUp = store.CatchUpOnce
	}
	if j.MaxWait > 0 {
		s := catalog.FormatDuration(j.MaxWait)
		p.MaxWait = &s
	}
	if j.StopGrace > 0 {
		s := catalog.FormatDuration(j.StopGrace)
		p.StopGrace = &s
	}
	if j.Spread > 0 {
		s := catalog.FormatDuration(j.Spread)
		p.Spread = &s
	}
	if j.Interruptible {
		t := true
		p.Interruptible = &t
	}
	if j.History > 0 {
		h := j.History
		p.History = &h
	}
	if j.HistoryDays > 0 {
		d := j.HistoryDays
		p.HistoryDays = &d
	}
	if j.Quiet {
		f := false
		p.Notify = &f
	}
	return p
}
