package service

import (
	"context"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

// estimateOf tells how long the runs of a job usually take, from its latest
// successful runs; ok is false until one succeeded.
func (s *Service) estimateOf(ctx context.Context, jobID int64) (store.DurationEstimate, bool, error) {
	ds, err := s.store.Durations(ctx, jobID, store.DurationRuns)
	if err != nil || len(ds) == 0 {
		return store.DurationEstimate{}, false, err
	}
	return store.EstimateDurations(ds), true, nil
}

// toDuration describes an estimate.
func toDuration(e store.DurationEstimate) *genjobs.UsualDuration {
	return &genjobs.UsualDuration{
		MedianSeconds: int(e.Median / time.Second),
		P90Seconds:    int(e.P90 / time.Second),
		Runs:          e.Runs,
		Tentative:     e.Tentative(),
	}
}

// durationNote tells whether a successful run took much longer (long) or
// much shorter (short) than the runs of its job usually do, by a firm
// estimate; nil for neither.
func durationNote(r *store.Run, e store.DurationEstimate, ok bool) *string {
	if !ok || e.Tentative() || r.Status != store.StatusSuccess || r.FinishedAt == nil {
		return nil
	}
	d := r.FinishedAt.Sub(r.StartedAt)
	var note string
	switch {
	case d > e.LongAfter():
		note = "long"
	case d < e.ShortBefore():
		note = "short"
	default:
		return nil
	}
	return &note
}
