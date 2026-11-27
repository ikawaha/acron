package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

// PauseJobs pauses the jobs that match the conditions.
func (s *Service) PauseJobs(ctx context.Context, p *genjobs.PauseJobsPayload) (*genjobs.BulkResult, error) {
	sel := &genjobs.JobSelector{Names: p.Names, Tag: p.Tag, Group: p.Group, State: p.State, All: p.All}
	return s.bulk(ctx, sel, func(j *store.Job, item *genjobs.BulkItem) error {
		changed, run, err := s.pause(ctx, j, p.StopRunning)
		if err != nil {
			return err
		}
		item.Result = "unchanged"
		if changed {
			item.Result = "paused"
		}
		if run != "" {
			item.Run = &run
		}
		return nil
	})
}

// ResumeJobs resumes the jobs that match the conditions.
func (s *Service) ResumeJobs(ctx context.Context, p *genjobs.JobSelector) (*genjobs.BulkResult, error) {
	return s.bulk(ctx, p, func(j *store.Job, item *genjobs.BulkItem) error {
		changed, err := s.resume(ctx, j)
		if err != nil {
			return err
		}
		item.Result = "unchanged"
		if changed {
			item.Result = "resumed"
		}
		return nil
	})
}

// bulk applies op to each job that matches sel, by name, and tells what
// became of each. A job it fails on does not stop the others. A name given
// that no job has is told as failed.
func (s *Service) bulk(ctx context.Context, sel *genjobs.JobSelector, op func(*store.Job, *genjobs.BulkItem) error) (*genjobs.BulkResult, error) {
	if len(sel.Names) == 0 && len(sel.Tag) == 0 && sel.Group == nil && len(sel.State) == 0 && !sel.All {
		return nil, genjobs.MakeBadRequest(errors.New("give the jobs to act on (names, tag, group or state), or all for every job"))
	}
	all, err := s.allJobs(ctx)
	if err != nil {
		return nil, err
	}
	res := &genjobs.BulkResult{Jobs: []*genjobs.BulkItem{}}
	for _, name := range sel.Names {
		if !slices.ContainsFunc(all, func(j *genjobs.Job) bool { return j.Name == name }) {
			msg := fmt.Sprintf("no job named %q", name)
			res.Jobs = append(res.Jobs, &genjobs.BulkItem{Name: name, Result: "failed", Error: &msg})
		}
	}
	for _, v := range all {
		if !matches(v, sel.Names, sel.State, sel.Tag, sel.Group) {
			continue
		}
		item := &genjobs.BulkItem{Name: v.Name, Job: v}
		res.Jobs = append(res.Jobs, item)
		j, err := s.store.GetJobByName(ctx, v.Name)
		if err == nil {
			err = op(j, item)
		}
		if err != nil {
			msg := err.Error()
			item.Result, item.Error, item.Run = "failed", &msg, nil
			continue
		}
		if got, err := s.withLastRun(ctx, j); err == nil {
			item.Job = got
		}
	}
	slices.SortFunc(res.Jobs, func(a, b *genjobs.BulkItem) int { return cmp.Compare(a.Name, b.Name) })
	return res, nil
}
