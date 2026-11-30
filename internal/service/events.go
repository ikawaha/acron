package service

import (
	"context"
	"fmt"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/notify"
	"github.com/ikawaha/acron/internal/store"
)

// ListEvents lists the events after an ID, or of a last while, or the
// latest ones. It keeps nothing of who saw what: the caller gives after.
func (s *Service) ListEvents(ctx context.Context, p *genjobs.ListEventsPayload) (*genjobs.EventList, error) {
	var after int64
	if p.After != nil {
		after = *p.After
	}
	var since time.Time
	if p.Since != nil {
		d, err := time.ParseDuration(*p.Since)
		if err != nil || d <= 0 {
			return nil, genjobs.MakeBadRequest(fmt.Errorf("since %q: give a duration such as 24h", *p.Since))
		}
		since = s.now().Add(-d)
	}
	events, err := s.store.Events(ctx, after, since, p.Limit)
	if err != nil {
		return nil, err
	}
	last, err := s.store.LastEventID(ctx)
	if err != nil {
		return nil, err
	}
	res := &genjobs.EventList{Events: make([]*genjobs.Event, 0, len(events)), LastID: last}
	for _, e := range events {
		res.Events = append(res.Events, s.toEvent(e))
	}
	return res, nil
}

func (s *Service) toEvent(e store.Event) *genjobs.Event {
	res := &genjobs.Event{
		ID: e.ID, Kind: e.Kind, Job: e.JobName, At: formatTime(e.At), Text: notify.Text(e, s.lang),
		Status: optional(e.Status), ErrorKind: optional(e.ErrorKind), Error: optional(e.Error),
	}
	if e.RunID != 0 {
		res.RunID = &e.RunID
	}
	if e.Failures != 0 {
		res.Failures = &e.Failures
	}
	if m := e.Missed; m != nil {
		res.Missed = &genjobs.MissedRuns{Jobs: m.Jobs, Ran: m.Ran, Skipped: m.Skipped, Since: formatTime(m.Since)}
		if m.AfterStart {
			res.Missed.AfterStart = &m.AfterStart
		}
	}
	return res
}
