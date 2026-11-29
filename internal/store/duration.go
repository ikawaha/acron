package store

import (
	"slices"
	"time"
)

// Of the estimate of how long the runs of a job take: the successful runs it
// looks at, the latest, and how many it needs not to be tentative.
const (
	DurationRuns     = 20
	FirmDurationRuns = 10
)

// DurationEstimate is how long the runs of a job usually take.
type DurationEstimate struct {
	Median time.Duration
	P90    time.Duration // the 90th percentile, the nearest rank
	Runs   int           // the successful runs it is computed from
}

// Tentative tells whether it is computed from too few runs to tell a run
// longer than usual.
func (e DurationEstimate) Tentative() bool { return e.Runs < FirmDurationRuns }

// LongAfter is how long a run may take before it is told of as much longer
// than usual: twice the p90, and 5 minutes past it at least, so that a short
// job a little late is not.
func (e DurationEstimate) LongAfter() time.Duration { return max(2*e.P90, e.P90+5*time.Minute) }

// ShortBefore is how long a successful run takes at least, unless it is told
// of as much shorter than usual (it may have done nothing): a tenth of the
// median, for a job that usually takes a minute or more; 0 for others.
func (e DurationEstimate) ShortBefore() time.Duration {
	if e.Median < time.Minute {
		return 0
	}
	return e.Median / 10
}

// EstimateDurations is the estimate of ds, how long successful runs took;
// ds must not be empty.
func EstimateDurations(ds []time.Duration) DurationEstimate {
	ds = slices.Clone(ds)
	slices.Sort(ds)
	n := len(ds)
	median := ds[n/2]
	if n%2 == 0 {
		median = (ds[n/2-1] + ds[n/2]) / 2
	}
	return DurationEstimate{Median: median, P90: ds[(9*n+9)/10-1], Runs: n}
}
