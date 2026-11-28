package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/store"
)

// ListGroups lists the groups of jobs.
func (s *Service) ListGroups(ctx context.Context) (*genjobs.GroupList, error) {
	v, err := s.groupView(ctx)
	if err != nil {
		return nil, err
	}
	return s.groupList(ctx, v)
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
	g := &store.Group{Name: p.Name, Description: deref(p.Description), MaxConcurrent: p.MaxConcurrent, Queue: p.Queue,
		Blackout: p.Blackout, Timezone: deref(p.Timezone)}
	if err := setDurations(g, p.MinGap, p.Cooldown, p.StarveAfter); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := catalog.ValidGroup(g); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := s.checkGroupBlackout(ctx, g); err != nil {
		return nil, err
	}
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
	set(&g.Queue, p.Queue)
	set(&g.Timezone, p.Timezone)
	if p.Blackout != nil {
		g.Blackout = p.Blackout
	}
	if p.MaxConcurrent != nil {
		g.MaxConcurrent = *p.MaxConcurrent
	}
	if err := setDurations(g, p.MinGap, p.Cooldown, p.StarveAfter); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := catalog.ValidGroup(g); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := s.checkGroupBlackout(ctx, g); err != nil {
		return nil, err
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

// setDurations sets the durations of a group that are given.
func setDurations(g *store.Group, minGap, cooldown, starveAfter *string) error {
	for _, f := range []struct {
		name string
		v    *string
		dst  *time.Duration
	}{{"min_gap", minGap, &g.MinGap}, {"cooldown", cooldown, &g.Cooldown}, {"starve_after", starveAfter, &g.StarveAfter}} {
		if f.v == nil {
			continue
		}
		d, err := catalog.ParseDuration(f.name, *f.v)
		if err != nil {
			return err
		}
		*f.dst = d
	}
	return nil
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
	act     map[string]store.GroupActivity
	now     time.Time
}

func (s *Service) groupView(ctx context.Context) (*groupView, error) {
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return nil, err
	}
	queued, snap, err := s.queue(ctx)
	if err != nil {
		return nil, err
	}
	return s.groupViewOf(jobs, queued, snap), nil
}

// groupViewOf is the groupView of the jobs, the queue and the state of the
// scheduler given, which were read together.
func (s *Service) groupViewOf(jobs []*store.Job, queued []*store.Run, snap scheduler.Queue) *groupView {
	v := &groupView{jobs: map[string][]string{}, waiting: map[string][]string{}, usage: snap.Usage,
		act: snap.Act, now: s.now()}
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
	return v
}

// groupList lists the groups as the view tells of them.
func (s *Service) groupList(ctx context.Context, v *groupView) (*genjobs.GroupList, error) {
	groups, err := s.store.ListGroups(ctx)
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

func (v *groupView) group(g *store.Group) *genjobs.Group {
	res := &genjobs.Group{
		Name:          g.Name,
		Description:   optional(g.Description),
		MaxConcurrent: g.MaxConcurrent,
		Queue:         g.Queue,
		StarveAfter:   catalog.FormatDuration(g.StarveAfter),
		InUse:         v.usage[g.Name],
		Jobs:          nonNilStrings(v.jobs[g.Name]),
		Waiting:       nonNilStrings(v.waiting[g.Name]),
		Version:       g.FileHash,
		Blackout:      g.Blackout,
		Timezone:      optional(g.Timezone),
	}
	if g.MinGap > 0 {
		d := catalog.FormatDuration(g.MinGap)
		res.MinGap = &d
	}
	if g.Cooldown > 0 {
		d := catalog.FormatDuration(g.Cooldown)
		res.Cooldown = &d
	}
	a := v.act[g.Name]
	if !a.LastStart.IsZero() {
		t := formatTime(a.LastStart)
		res.LastStartAt = &t
	}
	if !a.LastEnd.IsZero() {
		t := formatTime(a.LastEnd)
		res.LastEndAt = &t
	}
	var next time.Time
	if g.MinGap > 0 && !a.LastStart.IsZero() {
		next = a.LastStart.Add(g.MinGap)
	}
	if g.Cooldown > 0 && !a.LastEnd.IsZero() && a.LastEnd.Add(g.Cooldown).After(next) {
		next = a.LastEnd.Add(g.Cooldown)
	}
	if next.After(v.now) {
		t := formatTime(next)
		res.NextStartAt = &t
	}
	return res
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// checkGroupBlackout rejects a blackout of a group that, with those of a job
// of the group, leaves the job no time to run.
func (s *Service) checkGroupBlackout(ctx context.Context, g *store.Group) error {
	if len(g.Blackout) == 0 {
		return nil
	}
	list, err := s.store.ListGroups(ctx)
	if err != nil {
		return err
	}
	groups := store.GroupMap(list)
	groups[g.Name] = g
	names, err := s.store.JobsInGroup(ctx, g.Name)
	if err != nil {
		return err
	}
	for _, name := range names {
		j, err := s.store.GetJobByName(ctx, name)
		if err != nil {
			return err
		}
		if err := catalog.CheckBlackouts(j, groups, s.now()); err != nil {
			return genjobs.MakeBadRequest(fmt.Errorf("job %s: %w", name, err))
		}
	}
	return nil
}
