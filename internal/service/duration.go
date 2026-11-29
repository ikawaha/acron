package service

import (
	"context"
	"slices"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
)

// Of the estimate of how long the runs of a job take: the successful runs it
// looks at, the latest, and how many it needs not to be tentative.
const (
	durationRuns     = 20
	firmDurationRuns = 10
)

// duration tells how long the runs of a job usually take, from its latest
// successful runs; nil until one succeeded, and tentative until
// firmDurationRuns did.
func (s *Service) duration(ctx context.Context, jobID int64) (*genjobs.JobDuration, error) {
	ds, err := s.store.Durations(ctx, jobID, durationRuns)
	if err != nil || len(ds) == 0 {
		return nil, err
	}
	return estimate(ds), nil
}

// estimate is the median and the 90th percentile (the nearest rank) of ds.
func estimate(ds []time.Duration) *genjobs.JobDuration {
	ds = slices.Clone(ds)
	slices.Sort(ds)
	n := len(ds)
	median := ds[n/2]
	if n%2 == 0 {
		median = (ds[n/2-1] + ds[n/2]) / 2
	}
	p90 := ds[(9*n+9)/10-1] // the smallest that 90% of them are not above
	return &genjobs.JobDuration{
		MedianSeconds: int(median / time.Second),
		P90Seconds:    int(p90 / time.Second),
		Runs:          n,
		Tentative:     n < firmDurationRuns,
	}
}
