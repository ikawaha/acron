package service

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// capacityWarnings tells of the groups of a job of a within schedule whose
// slots its jobs cannot keep up with: by the usual duration of each job
// (the median of its latest successful runs) and how often it runs (a
// within schedule at least once in its within), the jobs of the group take
// more of its slots in an hour than it has, so the job may not succeed in
// time. Jobs that never succeeded, and paused ones, do not count.
func (s *Service) capacityWarnings(ctx context.Context, j *store.Job) ([]string, error) {
	if !j.Schedule.IsWithin() || len(j.Groups) == 0 {
		return nil, nil
	}
	groups := s.groupsByName(ctx)
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	// The slot time a job takes in an hour; 0 when it cannot be told.
	load := map[int64]time.Duration{}
	for _, k := range jobs {
		if !k.Enabled && k.ID != j.ID {
			continue
		}
		if k.ID == j.ID {
			k = j // as it is being saved
		}
		est, ok, err := s.estimateOf(ctx, k.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		load[k.ID] = time.Duration(runsPerHour(k, now)*float64(est.Median)) * time.Duration(max(k.Weight, 1))
	}
	var w []string
	for _, name := range j.Groups {
		g, ok := groups[name]
		if !ok {
			continue // groupWarnings tells of it
		}
		var used time.Duration
		for _, k := range jobs {
			if k.ID == j.ID || slices.Contains(k.Groups, name) {
				used += load[k.ID]
			}
		}
		have := time.Duration(g.MaxConcurrent) * time.Hour
		if used <= have {
			continue
		}
		if s.lang == "ja" {
			w = append(w, fmt.Sprintf("グループ %s のジョブは、ふだんの実行時間で見積もると 1 時間に slot を %s 使い、グループの %s（slot %d 個 × 1 時間）を超えます。このジョブが期限内に成功できないことがあります。max_concurrent を増やすか、ジョブの頻度や within を見直してください",
				name, roundMinutes(used), roundMinutes(have), g.MaxConcurrent))
		} else {
			w = append(w, fmt.Sprintf("the jobs of group %s take %s of its slots in an hour by their usual durations, more than its %s (%d slots × 1 hour): the job may not succeed in time. Raise max_concurrent, or run the jobs less often",
				name, roundMinutes(used), roundMinutes(have), g.MaxConcurrent))
		}
	}
	return w, nil
}

// runsPerHour is how often a job runs: a within schedule at least once in
// its within, another as its schedule says over the next day.
func runsPerHour(j *store.Job, now time.Time) float64 {
	if j.Schedule.IsWithin() {
		p, err := j.Schedule.WithinParams()
		if err != nil || p.Within <= 0 {
			return 0
		}
		return float64(time.Hour) / float64(p.Within)
	}
	times, err := j.NextN(now, 24*60)
	if err != nil {
		return 0
	}
	n := 0
	for _, t := range times {
		if t.Sub(now) <= 24*time.Hour {
			n++
		}
	}
	return float64(n) / 24
}

func roundMinutes(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh%dm", m/60, m%60)
}
