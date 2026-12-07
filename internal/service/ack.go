package service

import (
	"context"
	"fmt"
	"strings"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

type callerKey struct{}

// WithCaller tells the methods who sent a request, as the audit names them
// (kind:name), for what they keep of it: who acknowledged a failure.
func WithCaller(ctx context.Context, who string) context.Context {
	return context.WithValue(ctx, callerKey{}, who)
}

func callerOf(ctx context.Context) string {
	if who, _ := ctx.Value(callerKey{}).(string); who != "" {
		return who
	}
	return "unknown"
}

// acknowledged is the acknowledgement of a job in the state state with the
// latest run last: the one of the job, while the job is failing and that run
// is the one acknowledged; nil otherwise. A run after it, failed or not, puts
// it out of use without clearing it.
func acknowledged(j *store.Job, last *store.Run, state string) *genjobs.Acknowledgement {
	if state != stateFailing || j.Ack == nil || last == nil || j.Ack.Run != last.ID {
		return nil
	}
	return &genjobs.Acknowledgement{RunID: j.Ack.Run, At: formatTime(j.Ack.At), By: j.Ack.By, Note: optional(j.Ack.Note)}
}

// Acknowledge records that a person saw to the failure of a failing job, its
// latest run, so that the job is not among the jobs to see to until a run
// fails again.
func (s *Service) Acknowledge(ctx context.Context, p *genjobs.AcknowledgePayload) (*genjobs.Job, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	v, err := s.withLastRun(ctx, j)
	if err != nil {
		return nil, err
	}
	if v.State != stateFailing || v.LastRun == nil {
		return nil, genjobs.MakeBadRequest(fmt.Errorf("job %s is not failing (it is %s): only a failure is acknowledged", j.Name, v.State))
	}
	a := &store.Ack{Run: v.LastRun.ID, At: s.now(), By: callerOf(ctx)}
	if p.Note != nil {
		a.Note = strings.TrimSpace(*p.Note)
	}
	if err := s.store.SetAck(ctx, j.ID, a); err != nil {
		return nil, err
	}
	j.Ack = a
	return s.withLastRun(ctx, j)
}

// Unacknowledge takes back the acknowledgement of the failure of a job.
func (s *Service) Unacknowledge(ctx context.Context, p *genjobs.UnacknowledgePayload) (*genjobs.Job, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	if err := s.store.SetAck(ctx, j.ID, nil); err != nil {
		return nil, err
	}
	j.Ack = nil
	return s.withLastRun(ctx, j)
}
