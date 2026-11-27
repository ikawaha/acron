package service

import (
	"context"
	"fmt"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/store"
)

// ListItems lists the items that runs of a job took.
func (s *Service) ListItems(ctx context.Context, p *genjobs.ListItemsPayload) (*genjobs.ListItemsResult, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	items, err := s.store.ListItems(ctx, j.ID)
	if err != nil {
		return nil, err
	}
	res := &genjobs.ListItemsResult{Items: []*genjobs.SeenItem{}}
	for _, it := range items {
		if p.Status != nil && it.Status != *p.Status {
			continue
		}
		v := &genjobs.SeenItem{Key: it.Key, Status: it.Status, Attempts: it.Attempts,
			FirstSeen: formatTime(it.FirstSeen), UpdatedAt: formatTime(it.UpdatedAt)}
		if it.RunID != 0 {
			v.Run = &it.RunID
		}
		res.Items = append(res.Items, v)
	}
	return res, nil
}

// ResetItems forgets items of a job.
func (s *Service) ResetItems(ctx context.Context, p *genjobs.ResetItemsPayload) (*genjobs.ResetItemsResult, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	n, err := s.store.ResetItems(ctx, j.ID, p.Keys, deref(p.Status))
	if err != nil {
		return nil, err
	}
	return &genjobs.ResetItemsResult{Reset: n}, nil
}

// toCheck describes the check of a job, with its defaults filled in.
func toCheck(c *store.Check) *genjobs.Check {
	if c == nil {
		return nil
	}
	timeout := catalog.FormatDuration(c.Timeout)
	days := int(c.DedupeTTL / (24 * time.Hour))
	mode := c.Mode
	if mode == "" {
		mode = store.CheckBatch
	}
	return &genjobs.Check{Command: c.Command, Timeout: &timeout, Dedupe: &c.Dedupe, DedupeTTLDays: &days,
		MaxItems: &c.MaxItems, MaxItemAttempts: &c.MaxItemAttempts, Mode: &mode}
}

// fromCheck reads a check from a client; the job checks it and fills in the
// defaults.
func fromCheck(p *genjobs.Check) (*store.Check, error) {
	if p == nil {
		return nil, nil
	}
	c := &store.Check{Command: p.Command, Dedupe: p.Dedupe == nil || *p.Dedupe, Mode: deref(p.Mode)}
	if p.Timeout != nil && *p.Timeout != "" {
		d, err := time.ParseDuration(*p.Timeout)
		if err != nil {
			return nil, fmt.Errorf("check.timeout %q: write it as a duration such as 30s or 2m", *p.Timeout)
		}
		c.Timeout = d
	}
	if p.DedupeTTLDays != nil {
		c.DedupeTTL = time.Duration(*p.DedupeTTLDays) * 24 * time.Hour
	}
	if p.MaxItems != nil {
		c.MaxItems = *p.MaxItems
	}
	if p.MaxItemAttempts != nil {
		c.MaxItemAttempts = *p.MaxItemAttempts
	}
	return c, nil
}

// DryRun tells what a run of a job would do now, without running it.
func (s *Service) DryRun(ctx context.Context, p *genjobs.DryRunPayload) (*genjobs.DryRun, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	d, err := s.sched.DryRun(ctx, j)
	if err != nil {
		return nil, err
	}
	res := &genjobs.DryRun{WouldRun: d.WouldRun, Args: d.Args, Env: d.Env, Workdir: d.Workdir,
		TimeoutMinutes: int(d.Timeout / time.Minute), Error: optional(d.Error)}
	if text := d.Wait.Text(s.lang); text != "" {
		res.WaitReason = &text
	}
	if d.WouldRun {
		res.Stdin = &d.Stdin
		res.Processes = &d.Processes
	}
	if c := d.Check; c != nil {
		res.Check = &genjobs.DryCheck{Command: c.Command, Log: optional(c.Log), Error: optional(c.Error), Items: []*genjobs.DryItem{}}
		for _, it := range c.Items {
			res.Check.Items = append(res.Check.Items, &genjobs.DryItem{Key: it.Key, Line: it.Line, Status: it.Status})
		}
	}
	return res, nil
}
