package service

import (
	"cmp"
	"context"
	"slices"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

// Default page sizes of list. MCP clients get fewer jobs, since the result
// goes into the context of a model.
const (
	defaultLimit    = 100
	defaultMCPLimit = 20
)

type mcpKey struct{}

// WithMCP marks a request that comes from an MCP client.
func WithMCP(ctx context.Context) context.Context { return context.WithValue(ctx, mcpKey{}, true) }

func fromMCP(ctx context.Context) bool { v, _ := ctx.Value(mcpKey{}).(bool); return v }

// stateRank is the order of sort=state: the states that need attention first.
var stateRank = map[string]int{stateFailing: 0, stateBlocked: 1, stateOverdue: 2, stateStopped: 3, stateRunning: 4, stateQueued: 5, stateOK: 6, stateIdle: 7, statePaused: 8, stateDone: 9}

// rankOf is the place of a job in sort=state: a failing job whose failure
// was acknowledged after the states to see to, before stopped.
func rankOf(j *genjobs.Job) int {
	if j.Acknowledged != nil {
		return 2*stateRank[stateStopped] - 1
	}
	return 2 * stateRank[j.State]
}

// List lists jobs with their state, next run and latest run, sorted and in pages.
//
// The state of a job is computed, not stored, so all jobs are loaded and
// sorted here. That is fine for thousands of jobs; beyond that, the state
// would be stored to sort in SQL, without changing the API.
func (s *Service) List(ctx context.Context, p *genjobs.ListPayload) (*genjobs.JobList, error) {
	all, err := s.allJobs(ctx)
	if err != nil {
		return nil, err
	}
	res := &genjobs.JobList{Counts: countStates(all), Tags: countTags(all)}
	ferrs, err := s.store.FileErrors(ctx)
	if err != nil {
		return nil, err
	}
	for _, e := range ferrs {
		res.FileErrors = append(res.FileErrors, &genjobs.FileError{
			Name: e.Name, File: s.catalog.ErrorPath(e.Name), Error: e.Error, At: formatTime(e.At),
		})
	}

	jobs := slices.DeleteFunc(slices.Clone(all), func(j *genjobs.Job) bool {
		if p.Acknowledged != nil && (j.Acknowledged != nil) != *p.Acknowledged {
			return true
		}
		return !matches(j, nil, p.State, p.Tag, p.Group)
	})
	sortJobs(jobs, p.Sort, p.Order)
	res.Total = len(jobs)

	limit := defaultLimit
	if fromMCP(ctx) {
		limit = defaultMCPLimit
	}
	if p.Limit != nil {
		limit = *p.Limit
	}
	start := min(p.Offset, len(jobs))
	end := min(start+limit, len(jobs))
	res.Jobs = jobs[start:end]
	return res, nil
}

// matches reports whether a job meets all the conditions given: one of
// names, one of states, all the tags, the group.
func matches(j *genjobs.Job, names, states, tags []string, group *string) bool {
	if len(names) > 0 && !slices.Contains(names, j.Name) {
		return false
	}
	if len(states) > 0 && !slices.Contains(states, j.State) {
		return false
	}
	for _, t := range tags {
		if !slices.Contains(j.Tags, t) {
			return false // all the tags are needed
		}
	}
	return group == nil || slices.Contains(j.Groups, *group)
}

// countTags counts the jobs that have each tag, by tag.
func countTags(jobs []*genjobs.Job) []*genjobs.TagCount {
	n := map[string]int{}
	for _, j := range jobs {
		for _, t := range j.Tags {
			n[t]++
		}
	}
	res := make([]*genjobs.TagCount, 0, len(n))
	for t, c := range n {
		res = append(res, &genjobs.TagCount{Name: t, Jobs: c})
	}
	slices.SortFunc(res, func(a, b *genjobs.TagCount) int { return cmp.Compare(a.Name, b.Name) })
	return res
}

// allJobs loads every job with its state and latest run, by name.
func (s *Service) allJobs(ctx context.Context) ([]*genjobs.Job, error) {
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return nil, err
	}
	last, err := s.store.LastRuns(ctx)
	if err != nil {
		return nil, err
	}
	settled, err := s.store.LastSettledRuns(ctx)
	if err != nil {
		return nil, err
	}
	sums, err := s.store.RunSummaries(ctx)
	if err != nil {
		return nil, err
	}
	ferrs, err := s.fileErrors(ctx)
	if err != nil {
		return nil, err
	}
	usages, err := s.store.Usages(ctx, s.now())
	if err != nil {
		return nil, err
	}
	durations, err := s.store.AllDurations(ctx, store.DurationRuns)
	if err != nil {
		return nil, err
	}
	groups := s.groupsByName(ctx)
	res := make([]*genjobs.Job, 0, len(jobs))
	for _, j := range jobs {
		v := s.toJob(j, last[j.ID], settled[j.ID], sums[j.ID], ferrs, groups)
		v.Usage = toUsage(usages[j.ID])
		if ds := durations[j.ID]; len(ds) > 0 {
			v.UsualDuration = toDuration(store.EstimateDurations(ds))
		}
		res = append(res, v)
	}
	return res, nil
}

func countStates(jobs []*genjobs.Job) *genjobs.StateCounts {
	c := &genjobs.StateCounts{}
	for _, j := range jobs {
		if j.Acknowledged != nil {
			c.Acknowledged++
		}
		switch j.State {
		case stateFailing:
			c.Failing++
		case stateBlocked:
			c.Blocked++
		case stateOverdue:
			c.Overdue++
		case stateStopped:
			c.Stopped++
		case stateQueued:
			c.Queued++
		case stateRunning:
			c.Running++
		case stateOK:
			c.OK++
		case stateIdle:
			c.Idle++
		case statePaused:
			c.Paused++
		case stateDone:
			c.Done++
		}
	}
	return c
}

// sortJobs sorts jobs by key. order reverses the key (asc or desc); without
// it, each key has its natural order. Jobs without a value for the key (no
// next run, never ran) come last either way, and ties go by name.
func sortJobs(jobs []*genjobs.Job, key string, order *string) {
	var compare func(a, b *genjobs.Job) (int, bool) // result, and whether both have a value
	desc := false
	switch key {
	case "name":
		compare = func(a, b *genjobs.Job) (int, bool) { return cmp.Compare(a.Name, b.Name), true }
	case "next_run":
		compare = func(a, b *genjobs.Job) (int, bool) { return compareTimes(a.NextRunAt, b.NextRunAt) }
	case "last_run":
		desc = true
		compare = func(a, b *genjobs.Job) (int, bool) { return compareTimes(lastStarted(a), lastStarted(b)) }
	default: // state
		compare = func(a, b *genjobs.Job) (int, bool) { return cmp.Compare(rankOf(a), rankOf(b)), true }
	}
	if order != nil {
		desc = *order == "desc"
	}
	slices.SortStableFunc(jobs, func(a, b *genjobs.Job) int {
		c, both := compare(a, b)
		if both && desc {
			c = -c
		}
		if c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
}

func lastStarted(j *genjobs.Job) *string {
	if j.LastRun == nil {
		return nil
	}
	return &j.LastRun.StartedAt
}

// compareTimes compares two optional times (RFC 3339), putting a missing one
// last. The bool is false when one of them is missing, so that reversing the
// order keeps the missing ones last.
func compareTimes(a, b *string) (int, bool) {
	switch {
	case a == nil && b == nil:
		return 0, false
	case a == nil:
		return 1, false
	case b == nil:
		return -1, false
	}
	ta, errA := time.Parse(time.RFC3339, *a)
	tb, errB := time.Parse(time.RFC3339, *b)
	if errA != nil || errB != nil {
		return cmp.Compare(*a, *b), true
	}
	return ta.Compare(tb), true
}
