package server

import (
	"context"
	"errors"
	"time"

	gendaemon "github.com/ikawaha/acron/gen/daemon"
	goa "goa.design/goa/v3/pkg"
)

// daemonService serves the daemon service of the design: who a request is
// from, and the record of operations, which are the server's own.
type daemonService struct{ s *Server }

var _ gendaemon.Service = daemonService{}

// Whoami tells who the request is from, for the dashboard.
func (d daemonService) Whoami(ctx context.Context) (*gendaemon.WhoAmI, error) {
	id := IdentityFrom(ctx)
	res := &gendaemon.WhoAmI{Kind: id.Kind, Name: id.Name, Role: id.Role}
	if id.Session {
		res.Session = &id.Session
	}
	return res, nil
}

// Audit lists the record of operations, the newest first: 50 entries when
// the limit is left out or not positive, 500 at most.
func (d daemonService) Audit(ctx context.Context, p *gendaemon.AuditPayload) (*gendaemon.AuditList, error) {
	if d.s.audit == nil {
		return nil, gendaemon.MakeNotFound(errors.New("no audit"))
	}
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
	es, err := d.s.audit.Audit(ctx, target, before, limit)
	if err != nil {
		return nil, err
	}
	res := &gendaemon.AuditList{Entries: make([]*gendaemon.AuditEntry, 0, len(es))}
	for _, e := range es {
		res.Entries = append(res.Entries, &gendaemon.AuditEntry{
			ID: e.ID, At: e.At.Format(time.RFC3339Nano), Kind: e.Kind, Name: e.Name, Role: e.Role,
			Action: e.Action, Target: e.Target, Status: e.Status,
		})
	}
	return res, nil
}

// daemonAccess is the access of the methods of the daemon service, which
// all only read: the same check as ReadAccess of the jobs service.
type daemonAccess struct{}

var _ gendaemon.ServerInterceptors = daemonAccess{}

func (daemonAccess) ReadAccess(ctx context.Context, info gendaemon.ReadAccessInfo, next goa.Endpoint) (any, error) {
	if IdentityFrom(ctx).Role == "" {
		return nil, gendaemon.MakeForbidden(errors.New("forbidden: the request has no identity"))
	}
	return next(ctx, info.RawPayload())
}
