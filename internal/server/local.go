package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	genlocal "github.com/ikawaha/acron/gen/local"
	"github.com/ikawaha/acron/internal/store"
	goa "goa.design/goa/v3/pkg"
)

// localService serves the local service of the design, on the socket only:
// the logins of the dashboard, the API keys, the authorizations of OAuth and
// stopping the daemon, which only the user of the daemon may touch.
type localService struct{ s *Server }

var _ genlocal.Service = localService{}

// LoginCode gives a code that logs a browser in to the dashboard once, with
// the URL of the dashboard: the CLI knows the data directory (the socket),
// not always the address.
func (l localService) LoginCode(ctx context.Context) (*genlocal.LoginCode, error) {
	code, err := l.s.codes.issue(time.Now())
	if err != nil {
		return nil, err
	}
	return &genlocal.LoginCode{Code: code, ExpiresIn: int(loginCodeTTL / time.Second), URL: "http://" + l.s.addr}, nil
}

// EndSessions ends the logins of the dashboard in every browser.
func (l localService) EndSessions(ctx context.Context) (*genlocal.EndedSessions, error) {
	n, err := l.s.sessions.DeleteSessions(ctx, time.Now())
	if err != nil {
		return nil, err
	}
	return &genlocal.EndedSessions{Deleted: n}, nil
}

var errNoKeys = genlocal.MakeNotFound(errors.New("no API keys"))

// ListKeys lists the API keys, without their values.
func (l localService) ListKeys(ctx context.Context) (*genlocal.APIKeyList, error) {
	if l.s.keys == nil {
		return nil, errNoKeys
	}
	keys, err := l.s.keys.APIKeys(ctx)
	if err != nil {
		return nil, err
	}
	res := &genlocal.APIKeyList{Keys: make([]*genlocal.APIKeyInfo, 0, len(keys))}
	for _, k := range keys {
		info := &genlocal.APIKeyInfo{Name: k.Name, Role: k.Role, CreatedAt: k.CreatedAt.Format(time.RFC3339Nano)}
		if k.LastUsedAt != nil {
			last := k.LastUsedAt.Format(time.RFC3339Nano)
			info.LastUsedAt = &last
		}
		res.Keys = append(res.Keys, info)
	}
	return res, nil
}

// CreateKey makes an API key and gives its value, once; the daemon keeps its
// hash only.
func (l localService) CreateKey(ctx context.Context, p *genlocal.CreateKeyPayload) (*genlocal.NewAPIKey, error) {
	if l.s.keys == nil {
		return nil, errNoKeys
	}
	if p.Name == "default" {
		return nil, genlocal.MakeBadRequest(errors.New(`the name default is the token of the data directory: give another`))
	}
	value, err := newKey()
	if err != nil {
		return nil, err
	}
	if err := l.s.keys.CreateAPIKey(ctx, p.Name, p.Role, sessionHash(value), time.Now()); err != nil {
		if errors.Is(err, store.ErrKeyExists) {
			return nil, genlocal.MakeConflict(err)
		}
		return nil, err
	}
	return &genlocal.NewAPIKey{Name: p.Name, Role: p.Role, Key: value}, nil
}

// DeleteKey removes an API key: it is refused from the next request.
func (l localService) DeleteKey(ctx context.Context, p *genlocal.DeleteKeyPayload) error {
	if l.s.keys == nil {
		return errNoKeys
	}
	ok, err := l.s.keys.DeleteAPIKey(ctx, strings.TrimSpace(p.Name))
	if err != nil {
		return err
	}
	if !ok {
		return genlocal.MakeNotFound(fmt.Errorf("no API key has the name %q", p.Name))
	}
	return nil
}

var errNoOAuth = genlocal.MakeNotFound(errors.New("acron is not the authorization server of its MCP (server.oidc)"))

// ListOauth lists the families of OAuth tokens not expired.
func (l localService) ListOauth(ctx context.Context) (*genlocal.OAuthFamilyList, error) {
	if l.s.oauth == nil {
		return nil, errNoOAuth
	}
	fs, err := l.s.oauth.st.OAuthFamilies(ctx, l.s.oauth.now())
	if err != nil {
		return nil, err
	}
	res := &genlocal.OAuthFamilyList{Families: make([]*genlocal.OAuthFamily, 0, len(fs))}
	for _, f := range fs {
		res.Families = append(res.Families, &genlocal.OAuthFamily{Family: f.Family, Email: f.Email, ClientID: f.ClientID,
			ClientName: f.ClientName, Scope: f.Scope, Resource: f.Resource,
			RefreshedAt: f.RefreshedAt.Format(time.RFC3339Nano), ExpiresAt: f.ExpiresAt.Format(time.RFC3339Nano)})
	}
	return res, nil
}

// RevokeOauth takes back the families matching all the person, the client
// and the family given (one at least), with the consents of a person or a
// client and the codes given and not exchanged (a family has no code).
func (l localService) RevokeOauth(ctx context.Context, p *genlocal.RevokeOauthPayload) (*genlocal.RevokedOAuth, error) {
	if l.s.oauth == nil {
		return nil, errNoOAuth
	}
	email, client, family := revokeArgs(p)
	if email == "" && client == "" && family == "" {
		return nil, genlocal.MakeBadRequest(errors.New("give email, client or family"))
	}
	if family == "" {
		l.s.oauth.dropCodes(email, client)
	}
	n, err := l.s.oauth.st.RevokeOAuth(ctx, email, client, family)
	if err != nil {
		return nil, err
	}
	return &genlocal.RevokedOAuth{Families: n}, nil
}

// revokeArgs are the person (in lowercase), the client and the family of p,
// "" for those not given.
func revokeArgs(p *genlocal.RevokeOauthPayload) (email, client, family string) {
	get := func(v *string) string {
		if v == nil {
			return ""
		}
		return strings.TrimSpace(*v)
	}
	return strings.ToLower(get(p.Email)), get(p.Client), get(p.Family)
}

// Shutdown stops the daemon as a signal does: the stop only cancels the
// context of the daemon, whose servers answer this request before they close.
func (l localService) PrepareStop(ctx context.Context, p *genlocal.PrepareStopPayload) error {
	if l.s.prepareStop == nil {
		return genlocal.MakeNotFound(errors.New("not available"))
	}
	l.s.prepareStop(p.KeepRuns)
	return nil
}

func (l localService) Shutdown(ctx context.Context) error {
	if l.s.shutdown == nil {
		return genlocal.MakeNotFound(errors.New("not available"))
	}
	l.s.shutdown()
	return nil
}

// localAccess lets in only the requests on the socket (the guard of the TCP
// address never gives that identity), and names the operations that change
// something for the audit.
type localAccess struct{}

var _ genlocal.ServerInterceptors = localAccess{}

func (localAccess) LocalAccess(ctx context.Context, info genlocal.LocalAccessInfo, next goa.Endpoint) (any, error) {
	call := auditCallFrom(ctx)
	if call != nil {
		call.action, call.target = localOperation(info.Method(), info.RawPayload())
	}
	if id := IdentityFrom(ctx); id.Kind != KindSocket {
		err := fmt.Errorf("forbidden: %s %q: this is for the socket of the data directory only", id.Kind, id.Name)
		if call != nil {
			call.status = errorStatus(genlocal.MakeForbidden(err))
		}
		return nil, genlocal.MakeForbidden(err)
	}
	res, err := next(ctx, info.RawPayload())
	if err != nil && call != nil {
		call.status = errorStatus(err)
	}
	return res, err
}

// localOperation is the action and the target of a call of a method of the
// local service that changes something ("" for one that reads): the names
// of the payloads, which Goa checked.
func localOperation(method string, p any) (action, target string) {
	switch method {
	case "CreateKey":
		return "create_key", "key:" + p.(*genlocal.CreateKeyPayload).Name
	case "DeleteKey":
		return "delete_key", "key:" + strings.TrimSpace(p.(*genlocal.DeleteKeyPayload).Name)
	case "RevokeOauth":
		return "revoke_mcp", revokeTarget(p.(*genlocal.RevokeOauthPayload))
	case "EndSessions":
		return "end_sessions", "sessions"
	case "PrepareStop":
		if p.(*genlocal.PrepareStopPayload).KeepRuns {
			return "prepare_stop_keep_runs", "daemon"
		}
		return "prepare_stop", "daemon"
	case "Shutdown":
		return "shutdown", "daemon"
	}
	return "", ""
}

// revokeTarget is the target of a revocation: the person, the client and
// the family given, the family to its first 8 characters (the record keeps
// no whole ID of a family).
func revokeTarget(p *genlocal.RevokeOauthPayload) string {
	email, client, family := revokeArgs(p)
	var out []string
	if email != "" {
		out = append(out, "person:"+email)
	}
	if client != "" {
		out = append(out, "client:"+strings.ToLower(client))
	}
	if family != "" {
		f := strings.ToLower(family)
		if len(f) > 8 {
			f = f[:8] + "…"
		}
		out = append(out, "family:"+f)
	}
	return strings.Join(out, " ")
}
