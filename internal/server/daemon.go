package server

import (
	"context"
	"errors"

	gendaemon "github.com/ikawaha/acron/gen/daemon"
	goa "goa.design/goa/v3/pkg"
)

// daemonService serves the daemon service of the design: who a request is
// from, which is the server's own.
type daemonService struct{}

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
