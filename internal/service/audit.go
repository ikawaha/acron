package service

import (
	"context"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
)

// Audit lists the record of operations, the newest first: 50 entries when
// the limit is left out or not positive, 500 at most.
func (s *Service) Audit(ctx context.Context, p *genjobs.AuditPayload) (*genjobs.AuditList, error) {
	limit := 50
	if p.Limit != nil && *p.Limit > 0 {
		limit = min(*p.Limit, 500)
	}
	var target string
	var before int64
	if p.Target != nil {
		target = *p.Target
	}
	if p.Before != nil {
		before = *p.Before
	}
	es, err := s.store.Audit(ctx, target, before, limit)
	if err != nil {
		return nil, err
	}
	res := &genjobs.AuditList{Entries: make([]*genjobs.AuditEntry, 0, len(es))}
	for _, e := range es {
		res.Entries = append(res.Entries, &genjobs.AuditEntry{
			ID: e.ID, At: e.At.Format(time.RFC3339Nano), Kind: e.Kind, Name: e.Name, Role: e.Role,
			Action: e.Action, Target: e.Target, Status: e.Status,
		})
	}
	return res, nil
}
