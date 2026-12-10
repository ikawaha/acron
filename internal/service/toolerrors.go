package service

import (
	"context"
	"fmt"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

// maxToolErrorCounts is how many of the calls that failed most a list of
// the failed calls tells.
const maxToolErrorCounts = 20

// ListToolErrors lists a page of the calls of tools that failed in prompt
// runs, the latest recorded first, with the calls that failed most over all
// the pages and the totals of the runs of the while.
func (s *Service) ListToolErrors(ctx context.Context, p *genjobs.ListToolErrorsPayload) (*genjobs.ToolErrorList, error) {
	var f store.ToolErrorFilter
	if p.Job != nil {
		j, err := s.job(ctx, *p.Job)
		if err != nil {
			return nil, err
		}
		f.JobID = j.ID
	}
	if p.Tool != nil {
		f.Tool = *p.Tool
	}
	if p.Since != nil {
		d, err := time.ParseDuration(*p.Since)
		if err != nil || d <= 0 {
			return nil, genjobs.MakeBadRequest(fmt.Errorf("since %q: give a duration such as 24h", *p.Since))
		}
		f.Since = s.now().Add(-d)
	}
	if p.Before != nil {
		f.Before = *p.Before
	}
	// One more than asked tells whether there is a next page.
	rows, total, err := s.store.ListToolErrors(ctx, f, p.Limit+1)
	if err != nil {
		return nil, err
	}
	res := &genjobs.ToolErrorList{Errors: make([]*genjobs.ToolError, 0, len(rows)), Total: total, Calls: []*genjobs.ToolErrorCount{}}
	if len(rows) > p.Limit {
		rows = rows[:p.Limit]
		next := rows[len(rows)-1].ID
		res.NextBefore = &next
	}
	for _, e := range rows {
		res.Errors = append(res.Errors, &genjobs.ToolError{ID: e.ID, Job: e.Job, RunID: e.RunID, Item: optional(e.Item), At: formatTime(e.At),
			Tool: e.Tool, Call: e.Call, Message: e.Message})
	}
	counts, err := s.store.ToolErrorCounts(ctx, f, maxToolErrorCounts)
	if err != nil {
		return nil, err
	}
	for _, c := range counts {
		res.Calls = append(res.Calls, &genjobs.ToolErrorCount{Job: c.Job, Tool: c.Tool, Call: c.Call, Count: c.Count, Runs: c.Runs,
			LastAt: formatTime(c.LastAt), LastMessage: c.LastMessage})
	}
	if res.Runs, res.ToolCalls, res.FailedToolCalls, err = s.store.ToolCallTotals(ctx, f.JobID, f.Since); err != nil {
		return nil, err
	}
	return res, nil
}
