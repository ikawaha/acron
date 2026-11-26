package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/store"
)

// ListGroups lists the groups of jobs.
func (s *Service) ListGroups(ctx context.Context) (*genjobs.GroupList, error) {
	groups, err := s.store.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.groupView(ctx)
	if err != nil {
		return nil, err
	}
	res := &genjobs.GroupList{Groups: make([]*genjobs.Group, 0, len(groups)), Undefined: []string{}}
	defined := map[string]bool{}
	for _, g := range groups {
		defined[g.Name] = true
		res.Groups = append(res.Groups, v.group(g))
	}
	for name := range v.jobs {
		if !defined[name] {
			res.Undefined = append(res.Undefined, name)
		}
	}
	slices.Sort(res.Undefined)
	return res, nil
}

// GetGroup gets a group of jobs.
func (s *Service) GetGroup(ctx context.Context, p *genjobs.GetGroupPayload) (*genjobs.Group, error) {
	g, err := s.group(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	v, err := s.groupView(ctx)
	if err != nil {
		return nil, err
	}
	return v.group(g), nil
}

// CreateGroup creates a group of jobs.
func (s *Service) CreateGroup(ctx context.Context, p *genjobs.CreateGroupPayload) (*genjobs.Group, error) {
	g := &store.Group{Name: p.Name, Description: deref(p.Description), MaxConcurrent: p.MaxConcurrent}
	if err := s.catalog.CreateGroup(ctx, g); errors.Is(err, catalog.ErrExists) {
		return nil, genjobs.MakeConflict(fmt.Errorf("a group named %q exists, or a file %s", p.Name, s.catalog.GroupPath(p.Name)))
	} else if err != nil {
		return nil, err
	}
	return s.GetGroup(ctx, &genjobs.GetGroupPayload{Name: g.Name})
}

// UpdateGroup changes a group of jobs.
func (s *Service) UpdateGroup(ctx context.Context, p *genjobs.UpdateGroupPayload) (*genjobs.Group, error) {
	g, err := s.group(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	set(&g.Description, p.Description)
	if p.MaxConcurrent != nil {
		g.MaxConcurrent = *p.MaxConcurrent
	}
	switch err := s.catalog.UpdateGroup(ctx, g, deref(p.Version)); {
	case errors.Is(err, catalog.ErrNoGroup):
		return nil, genjobs.MakeNotFound(fmt.Errorf("no group named %q", p.Name))
	case errors.Is(err, catalog.ErrStale):
		return nil, genjobs.MakeConflict(fmt.Errorf("group %q changed since it was read; get it and try again", p.Name))
	case errors.Is(err, catalog.ErrChanged):
		return nil, genjobs.MakeConflict(fmt.Errorf("the file %s changed on disk; get the group and try again", s.catalog.GroupPath(p.Name)))
	case err != nil:
		return nil, err
	}
	return s.GetGroup(ctx, &genjobs.GetGroupPayload{Name: g.Name})
}

// DeleteGroup deletes a group that no job is in.
func (s *Service) DeleteGroup(ctx context.Context, p *genjobs.DeleteGroupPayload) error {
	switch err := s.catalog.DeleteGroup(ctx, p.Name); {
	case errors.Is(err, catalog.ErrNoGroup):
		return genjobs.MakeNotFound(fmt.Errorf("no group named %q", p.Name))
	case errors.Is(err, catalog.ErrInUse):
		return genjobs.MakeConflict(fmt.Errorf("group %q: %w; take them out of it first", p.Name, err))
	default:
		return err
	}
}

func (s *Service) group(ctx context.Context, name string) (*store.Group, error) {
	g, err := s.store.GetGroup(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, genjobs.MakeNotFound(fmt.Errorf("no group named %q", name))
	}
	return g, err
}

// groupView is what the groups are used for now.
type groupView struct {
	jobs    map[string][]string // group -> its jobs, by name
	waiting map[string][]string // group -> the jobs whose run waits, in the order of the queue
	usage   map[string]int      // group -> slots in use
}

func (s *Service) groupView(ctx context.Context) (*groupView, error) {
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return nil, err
	}
	queued, err := s.store.QueuedRuns(ctx)
	if err != nil {
		return nil, err
	}
	v := &groupView{jobs: map[string][]string{}, waiting: map[string][]string{}, usage: s.sched.Usage()}
	byID := map[int64]*store.Job{}
	for _, j := range jobs {
		byID[j.ID] = j
		for _, g := range j.Groups {
			v.jobs[g] = append(v.jobs[g], j.Name)
		}
	}
	for _, r := range queued {
		if j, ok := byID[r.JobID]; ok {
			for _, g := range j.Groups {
				v.waiting[g] = append(v.waiting[g], j.Name)
			}
		}
	}
	return v, nil
}

func (v *groupView) group(g *store.Group) *genjobs.Group {
	return &genjobs.Group{
		Name:          g.Name,
		Description:   optional(g.Description),
		MaxConcurrent: g.MaxConcurrent,
		InUse:         v.usage[g.Name],
		Jobs:          nonNilStrings(v.jobs[g.Name]),
		Waiting:       nonNilStrings(v.waiting[g.Name]),
		Version:       g.FileHash,
	}
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
