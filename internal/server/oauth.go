package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ikawaha/acron/internal/store"
)

// acron as the authorization server of its MCP (OAuth 2.1, as the MCP
// specification asks of a remote server), so that a client such as Claude
// Code uses the MCP of a daemon on a server as the person who runs it:
//
//   - the metadata of the protected resource (RFC 9728) and of the
//     authorization server (RFC 8414), and a 401 on /mcp that points to them;
//   - dynamic client registration (RFC 7591), of public clients that get the
//     code back on the loopback of the machine of the person (RFC 8252);
//   - the authorization code with PKCE (S256), the person logged in with the
//     OIDC provider of the dashboard (server.oidc), and their consent;
//   - access tokens for /mcp only, refresh tokens turned at each use (one
//     used again takes back its family), and their revocation (RFC 7009).
//
// The role over MCP is the least of the role of the person (server.users),
// the scope of the token (acron:read, acron:write) and server.mcp.

// Scopes of the tokens: write holds read.
const (
	scopeRead  = "acron:read"
	scopeWrite = "acron:write"
)

// The lifetimes of what the authorization server gives.
const (
	authCodeTTL     = time.Minute
	accessTokenTTL  = time.Hour
	refreshTokenTTL = 30 * 24 * time.Hour
	// authRequestTTL is how long a person may take on the page of consent.
	authRequestTTL = 10 * time.Minute
	// writeConsentTTL is how long a consent to write gives codes with no
	// page: after it, the page asks again (a consent to read is kept), so
	// that a program of the machine opening the browser for a client cannot
	// get a token that writes long after the person last said yes.
	writeConsentTTL = 7 * 24 * time.Hour
	// clientIdleTTL is how long an unused client is kept.
	clientIdleTTL = 30 * 24 * time.Hour
	// clientUnletTTL is how long a client that no person let in (no
	// consent, no token) is kept: longer than a login with the consent
	// takes, and short enough that registrationsPerMinute*clientUnletTTL
	// stays far below maxClients, so that the registrations anyone may send
	// cannot fill the room of the clients people use.
	clientUnletTTL = 30 * time.Minute
	// maxClients bounds the clients kept; registrations past it are refused.
	maxClients = 1000
	// registrationsPerMinute bounds the registrations, which anyone may send.
	registrationsPerMinute = 20
	// registrationsPerSourcePerMinute bounds the registrations of one source
	// (sourceOf), so that one sender cannot take the whole minute of
	// registrationsPerMinute from the others.
	registrationsPerSourcePerMinute = 5
	// maxFamiliesPerPerson bounds the authorizations (families of tokens)
	// a person keeps; a new one past it takes back the one refreshed the
	// longest ago.
	maxFamiliesPerPerson = 20
	// maxAuthCodes bounds the codes given and not exchanged;
	// maxAuthCodesPerPerson those of one person, so that one person cannot
	// take the room of the others (a remembered consent gives a code with no
	// page, as often as asked).
	maxAuthCodes          = 10000
	maxAuthCodesPerPerson = 10
	// The prefixes of the tokens, so that a token tells what it is.
	accessTokenPrefix  = "acron_at_"
	refreshTokenPrefix = "acron_rt_"
)

// OAuthStore keeps the clients, the consents and the tokens.
type OAuthStore interface {
	CreateOAuthClient(ctx context.Context, c store.OAuthClient) error
	OAuthClientByID(ctx context.Context, id string) (store.OAuthClient, bool, error)
	TouchOAuthClient(ctx context.Context, id string, now time.Time) error
	PruneOAuthClients(ctx context.Context, before, unusedBefore time.Time) (int, error)
	OAuthConsent(ctx context.Context, email, clientID string) (string, time.Time, bool, error)
	SaveOAuthConsent(ctx context.Context, email, clientID, scope string, now time.Time) error
	CreateOAuthTokens(ctx context.Context, now time.Time, maxFamilies int, ts ...store.OAuthToken) error
	RotateOAuthTokens(ctx context.Context, now time.Time, parent string, ts ...store.OAuthToken) error
	OAuthAccessToken(ctx context.Context, hash string, now time.Time) (store.OAuthToken, bool, error)
	UseOAuthRefreshToken(ctx context.Context, hash, family string, now time.Time) (store.OAuthToken, bool, error)
	RevokeOAuthToken(ctx context.Context, hash, clientID string) error
	OAuthFamilies(ctx context.Context, now time.Time) ([]store.OAuthFamily, error)
	RevokeOAuth(ctx context.Context, email, clientID, family string) (int, error)
}

// oauthServer is the authorization server.
type oauthServer struct {
	st OAuthStore
	// mcpRole is the most a person may do over MCP (server.mcp).
	mcpRole func(email string) string
	// base is server.url (the issuer); resource is the URL of /mcp, and
	// apiResource of the REST API (/api), for the CLI.
	base, resource, apiResource string
	now                         func() time.Time
	// cimd takes the clients by their documents (CIMD), nil for none;
	// registration lets clients register themselves (RFC 7591).
	cimd         *cimdResolver
	registration bool

	mu        sync.Mutex
	codes     map[string]authCode // by the hash of the code
	regWindow time.Time           // the minute of registrations counted
	regCount  int
	regBy     map[string]int // the registrations of the minute by source
	// regMu makes the check of maxClients and the save of a client one
	// step, so that registrations at once do not pass maxClients.
	regMu sync.Mutex
}

// authCode is an authorization code given and not exchanged yet.
type authCode struct {
	clientID, redirectURI, challenge, email, scope, resource string
	exp                                                      time.Time
}

// SetOAuth makes the daemon the authorization server of its MCP, for the
// people of the OIDC provider (SetOIDC, which it needs) and the roles of
// SetRoles; mcpRole is the most each may do over MCP.
func (s *Server) SetOAuth(st OAuthStore, mcpRole func(email string) string) {
	base := strings.TrimRight(s.publicOrigin, "/")
	s.oauth = &oauthServer{st: st, mcpRole: mcpRole, base: base, resource: base + "/mcp", apiResource: base + "/api", now: time.Now, codes: map[string]authCode{}, registration: true}
}

// SetMCPClients sets which clients of the MCP log in (after SetOAuth): the
// client_id of those taken by their document of CIMD (server.mcp.clients),
// and whether others may register themselves (server.mcp.registration).
func (s *Server) SetMCPClients(cimd []string, registration bool) {
	if len(cimd) > 0 {
		s.oauth.cimd = newCIMDResolver(cimd)
	} else {
		s.oauth.cimd = nil
	}
	s.oauth.registration = registration
}

// ProbeMCPClients fetches the documents of the clients of CIMD, so that the
// daemon tells at its start the ones it cannot (no way out to the Internet,
// say): by client_id, why not.
func (s *Server) ProbeMCPClients(ctx context.Context) map[string]error {
	if s.oauth == nil || s.oauth.cimd == nil {
		return nil
	}
	return s.oauth.cimd.probe(ctx)
}

// client returns the client of id: by its document (CIMD) for an https URL,
// else as it registered. ok false when there is none; err for a document
// that cannot be had or is not good, told to the person.
func (o *oauthServer) client(ctx context.Context, id string) (store.OAuthClient, bool, error) {
	if id == cliClientID {
		return cliClient, true, nil
	}
	if !isCIMD(id) {
		return o.st.OAuthClientByID(ctx, id)
	}
	if o.cimd == nil {
		return store.OAuthClient{}, false, nil
	}
	c, err := o.cimd.resolve(ctx, id)
	if errors.Is(err, errCIMDNotListed) {
		return c, false, nil
	}
	return c, err == nil, err
}

// resourceMetadataURL is where a client reads of /mcp (RFC 9728).
func (o *oauthServer) resourceMetadataURL() string {
	return o.base + "/.well-known/oauth-protected-resource/mcp"
}

// challenge is the WWW-Authenticate of a 401 or 403 on /mcp.
func (o *oauthServer) challenge(errCode, scope string) string {
	v := `Bearer resource_metadata="` + o.resourceMetadataURL() + `"`
	if errCode != "" {
		v += `, error="` + errCode + `"`
	}
	if scope != "" {
		v += `, scope="` + scope + `"`
	}
	return v
}

// oauthPaths are the paths of the authorization server: each checks who
// sends it by itself, so the guard lets them through.
func oauthPath(p string) bool {
	switch p {
	case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource/api",
		"/.well-known/oauth-authorization-server", "/oauth/register", "/oauth/authorize",
		"/oauth/consent", "/oauth/token", "/oauth/revoke":
		return true
	}
	return false
}

func (s *Server) handleOAuth(root *http.ServeMux) {
	root.HandleFunc("GET /.well-known/oauth-protected-resource", s.resourceMetadata)
	root.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.resourceMetadata)
	root.HandleFunc("GET /.well-known/oauth-protected-resource/api", s.resourceMetadata)
	root.HandleFunc("GET /.well-known/oauth-authorization-server", s.serverMetadata)
	root.HandleFunc("POST /oauth/register", s.oauthRegister)
	root.HandleFunc("GET /oauth/authorize", s.oauthAuthorize)
	root.HandleFunc("POST /oauth/consent", s.oauthConsentAnswer)
	root.HandleFunc("POST /oauth/token", s.oauthToken)
	root.HandleFunc("POST /oauth/revoke", s.oauthRevoke)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// oauthError is an error of the token or registration endpoint (RFC 6749 5.2).
func oauthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

func (s *Server) resourceMetadata(w http.ResponseWriter, r *http.Request) {
	o := s.oauth
	if o == nil {
		http.NotFound(w, r)
		return
	}
	// Only acron:read is told of (RFC 9728 lets a server leave scopes out):
	// a client such as Claude Code asks for all the scopes it is told of,
	// and should get no more than read at first; acron:write it asks for
	// when a change gets 403 insufficient_scope, and the person consents.
	m := map[string]any{
		"resource": o.resource, "authorization_servers": []string{o.base},
		"scopes_supported": []string{scopeRead}, "bearer_methods_supported": []string{"header"},
		"resource_name": "acron",
	}
	if strings.HasSuffix(r.URL.Path, "/api") {
		// The REST API, for the CLI (acron login), which asks for the
		// scope it wants.
		m["resource"], m["resource_name"], m["scopes_supported"] = o.apiResource, "acron REST API", []string{scopeRead, scopeWrite}
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) serverMetadata(w http.ResponseWriter, r *http.Request) {
	o := s.oauth
	if o == nil {
		http.NotFound(w, r)
		return
	}
	m := map[string]any{
		"issuer":                                         o.base,
		"authorization_endpoint":                         o.base + "/oauth/authorize",
		"token_endpoint":                                 o.base + "/oauth/token",
		"revocation_endpoint":                            o.base + "/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"scopes_supported":                               []string{scopeRead}, // acron:write is given when asked; see resourceMetadata
		"authorization_response_iss_parameter_supported": true,
	}
	if o.registration {
		m["registration_endpoint"] = o.base + "/oauth/register"
	}
	if o.cimd != nil {
		// A client that can (Claude Code) then comes by its document,
		// and registers nothing.
		m["client_id_metadata_document_supported"] = true
	}
	writeJSON(w, http.StatusOK, m)
}

// loopbackRedirect checks a redirect URI of a client: http on the loopback
// of the machine of the person (RFC 8252 7.3), where a program of theirs
// gets the code. A client elsewhere could get the codes of anyone who
// consented to it.
func loopbackRedirect(v string) (*url.URL, bool) {
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return u, true
	}
	return nil, false
}

// sameRedirect reports whether redirect is one the client registered: the
// same but for the port, which a program on the loopback picks when it
// starts (RFC 8252 7.3).
func sameRedirect(registered []string, redirect string) bool {
	u, ok := loopbackRedirect(redirect)
	if !ok {
		return false
	}
	for _, v := range registered {
		if g, ok := loopbackRedirect(v); ok && g.Hostname() == u.Hostname() && g.Path == u.Path && g.RawQuery == u.RawQuery {
			return true
		}
	}
	return false
}

// cleanName is the name a client gives of itself, to show: without control
// characters, at most 64 characters.
func cleanName(v string) string {
	v = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, strings.TrimSpace(v))
	if rs := []rune(v); len(rs) > 64 {
		v = string(rs[:64])
	}
	if v == "" {
		v = "(no name)"
	}
	return v
}

// sourceOf tells where a request comes from, for the bounds of what anyone
// may send: the address the proxy in front saw, which it adds at the end of
// X-Forwarded-For (as the ALB of AWS, nginx and Caddy do), or that of the
// peer without the header. An IPv6 address counts by its /64, which one
// host may hold all of. Where the proxy adds nothing, a sender may name any
// source, and only registrationsPerMinute bounds it.
func sourceOf(r *http.Request) string {
	v := r.RemoteAddr
	if h, _, err := net.SplitHostPort(v); err == nil {
		v = h
	}
	if xs := r.Header.Values("X-Forwarded-For"); len(xs) > 0 {
		last := xs[len(xs)-1]
		if i := strings.LastIndexByte(last, ','); i >= 0 {
			last = last[i+1:]
		}
		v = strings.TrimSpace(last)
	}
	if h, _, err := net.SplitHostPort(v); err == nil {
		v = h // a proxy may write the port of the peer too
	}
	a, err := netip.ParseAddr(v)
	if err != nil {
		// Not an address: one source for all such values, so that
		// different strings are not different sources.
		return "?"
	}
	if a = a.Unmap(); a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

// oauthRegister registers a client (RFC 7591): public, with loopback redirects.
func (s *Server) oauthRegister(w http.ResponseWriter, r *http.Request) {
	o := s.oauth
	if o == nil || !o.registration {
		http.NotFound(w, r)
		return
	}
	var in struct {
		RedirectURIs            []string `json:"redirect_uris"`
		ClientName              string   `json:"client_name"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "the body is not JSON")
		return
	}
	if in.TokenEndpointAuthMethod != "" && in.TokenEndpointAuthMethod != "none" {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "only public clients (token_endpoint_auth_method none) are taken")
		return
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > 10 {
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "give 1 to 10 redirect_uris")
		return
	}
	for _, v := range in.RedirectURIs {
		if _, ok := loopbackRedirect(v); !ok || len(v) > 512 {
			oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "a redirect URI must be http on the loopback (localhost, 127.0.0.1, [::1]): "+v)
			return
		}
	}
	for _, g := range in.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported grant type "+g)
			return
		}
	}
	for _, t := range in.ResponseTypes {
		if t != "code" {
			oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported response type "+t)
			return
		}
	}
	// Count the registrations that would be kept, so that requests that are
	// refused do not use the room of the minute; regBy holds no more
	// sources than registrationsPerMinute.
	now, src := o.now(), sourceOf(r)
	o.mu.Lock()
	if now.Sub(o.regWindow) >= time.Minute {
		o.regWindow, o.regCount, o.regBy = now, 0, map[string]int{}
	}
	over := o.regCount >= registrationsPerMinute || o.regBy[src] >= registrationsPerSourcePerMinute
	if !over {
		o.regCount++
		o.regBy[src]++
	}
	o.mu.Unlock()
	if over {
		oauthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many registrations; try again in a minute")
		return
	}
	o.regMu.Lock()
	defer o.regMu.Unlock()
	n, err := o.st.PruneOAuthClients(r.Context(), now.Add(-clientIdleTTL), now.Add(-clientUnletTTL))
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "cannot read the clients")
		return
	}
	if n >= maxClients {
		oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "too many clients")
		return
	}
	id, err := randomHex(16)
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	c := store.OAuthClient{ID: "acron_client_" + id, Name: cleanName(in.ClientName), RedirectURIs: in.RedirectURIs, CreatedAt: now, LastUsedAt: now}
	if err := o.st.CreateOAuthClient(r.Context(), c); err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "cannot keep the client")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id": c.ID, "client_id_issued_at": now.Unix(), "client_name": c.Name, "redirect_uris": c.RedirectURIs,
		"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
	})
}

// requestedScope reads the scope a client asks for: acron:read when it asks
// none, acron:write when it asks for write; "" for a scope acron does not
// give. Scopes of OpenID it may add are let be.
func requestedScope(v string) string {
	scope := scopeRead
	for _, f := range strings.Fields(v) {
		switch f {
		case scopeRead:
		case scopeWrite:
			scope = scopeWrite
		case "openid", "offline_access", "email", "profile":
		default:
			return ""
		}
	}
	return scope
}

// effectiveRole is the role of a person with a token of scope for resource:
// the least of their role and the scope, and over MCP of server.mcp too
// (the MCP is used by Claude, which may follow words of what it read); ""
// when they are out.
func (s *Server) effectiveRole(email, scope, resource string) string {
	role := ""
	if s.roleOf != nil {
		role = s.roleOf(email)
	}
	switch {
	case role == "":
		return ""
	case scope != scopeWrite:
		return store.RoleRead
	case resource != store.OAuthAPI && s.oauth.mcpRole(email) != store.RoleWrite:
		return store.RoleRead
	}
	return role
}

// grantable is the scope the authorization server gives a person who asked
// for scope for resource: write only when they may write with it.
func (s *Server) grantable(email, scope, resource string) string {
	if scope == scopeWrite && s.effectiveRole(email, scopeWrite, resource) == store.RoleWrite {
		return scopeWrite
	}
	return scopeRead
}

// The client of the CLI of acron (acron login), which acron knows without a
// registration: public, with redirects on the loopback, for the REST API
// only. Every copy of acron gives this client_id.
const cliClientID = "acron_cli"

var cliClient = store.OAuthClient{ID: cliClientID, Name: "acron CLI",
	RedirectURIs: []string{"http://127.0.0.1/callback", "http://localhost/callback", "http://[::1]/callback"}}

// sharedClient reports whether the client_id of a client is the same for all
// its copies, which any program of the machine may give: a client by its
// document (CIMD) or the CLI. The page of consent asks for them each time.
func sharedClient(id string) bool { return isCIMD(id) || id == cliClientID }

// resourceOf reads the resource a client asks for (RFC 8707) by its URL:
// the MCP for the clients of the MCP, the REST API for the CLI. "" for a
// resource the client may not have.
func (o *oauthServer) resourceOf(clientID, v string) string {
	v = strings.TrimRight(v, "/")
	if clientID == cliClientID {
		if v == o.apiResource {
			return store.OAuthAPI
		}
		return ""
	}
	if v == "" || v == o.resource {
		return store.OAuthMCP
	}
	return ""
}

// resourceURL is the URL of a resource.
func (o *oauthServer) resourceURL(resource string) string {
	if resource == store.OAuthAPI {
		return o.apiResource
	}
	return o.resource
}

// authRequest is an authorization request checked, carried through the
// login and the page of consent, signed.
type authRequest struct {
	ClientID, RedirectURI, State, Challenge, Scope string
	Exp                                            int64
	// Session is the login the page of consent was shown to (csrfOf its
	// session), which alone may post the request.
	Session string `json:",omitempty"`
	// Resource is what the tokens will be for: store.OAuthMCP or OAuthAPI.
	Resource string `json:",omitempty"`
}

// sealRequest and openRequest sign an authorization request with the key of
// the OIDC login, so that the page of consent cannot be given another.
func (s *Server) sealRequest(a authRequest) string {
	b, _ := json.Marshal(a)
	body := base64.RawURLEncoding.EncodeToString(b)
	m := hmac.New(sha256.New, s.oidc.key)
	m.Write([]byte("authreq." + body))
	return body + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *Server) openRequest(v string) (authRequest, bool) {
	body, sig, ok := strings.Cut(v, ".")
	if !ok {
		return authRequest{}, false
	}
	m := hmac.New(sha256.New, s.oidc.key)
	m.Write([]byte("authreq." + body))
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, m.Sum(nil)) {
		return authRequest{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(body)
	var a authRequest
	if err != nil || json.Unmarshal(b, &a) != nil || s.oauth.now().Unix() >= a.Exp {
		return authRequest{}, false
	}
	return a, true
}

// csrfOf is the token of the form of consent for the session of the cookie
// value: the page and the post must come from the same browser.
func (s *Server) csrfOf(session string) string {
	m := hmac.New(sha256.New, s.oidc.key)
	m.Write([]byte("consent." + session))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// redirectBack sends the browser back to the client with params, the state
// and the issuer (RFC 9207).
func (s *Server) redirectBack(w http.ResponseWriter, r *http.Request, a authRequest, params url.Values) {
	u, _ := url.Parse(a.RedirectURI)
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	if a.State != "" {
		q.Set("state", a.State)
	}
	q.Set("iss", s.oauth.base)
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// oauthAuthorize checks an authorization request (GET /oauth/authorize), logs the
// person in with the OIDC provider if they are not, and asks their consent
// (or gives the code, when they consented to the client before).
func (s *Server) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	o := s.oauth
	if o == nil || s.oidc == nil {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	// Until the client and its redirect are known good, errors are shown,
	// not sent to a redirect that may be anyone's.
	c, ok, err := o.client(r.Context(), q.Get("client_id"))
	switch {
	case errors.Is(err, errCIMDUnavailable):
		slog.WarnContext(r.Context(), "cannot fetch the document of an MCP client", "client", q.Get("client_id"), "error", err)
		http.Error(w, err.Error()+"\nacron fetches the document of the client at its client_id: let the daemon reach it, or take the client by registration (server.mcp.registration: true)", http.StatusServiceUnavailable)
		return
	case err != nil && isCIMD(q.Get("client_id")):
		slog.WarnContext(r.Context(), "the document of an MCP client is not good", "client", q.Get("client_id"), "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		http.Error(w, "cannot read the clients", http.StatusInternalServerError)
		return
	case !ok && isCIMD(q.Get("client_id")):
		http.Error(w, "the client "+q.Get("client_id")+" is not one acron takes (server.mcp.clients)", http.StatusBadRequest)
		return
	case !ok:
		http.Error(w, "unknown client_id; register the client again", http.StatusBadRequest)
		return
	}
	if !sameRedirect(c.RedirectURIs, q.Get("redirect_uri")) {
		http.Error(w, "redirect_uri is not one the client registered", http.StatusBadRequest)
		return
	}
	a := authRequest{ClientID: c.ID, RedirectURI: q.Get("redirect_uri"), State: q.Get("state"), Challenge: q.Get("code_challenge")}
	fail := func(code, desc string) {
		s.redirectBack(w, r, a, url.Values{"error": {code}, "error_description": {desc}})
	}
	switch {
	case q.Get("response_type") != "code":
		fail("unsupported_response_type", "give response_type code")
		return
	case q.Get("code_challenge_method") != "S256" || len(a.Challenge) < 43 || len(a.Challenge) > 128:
		fail("invalid_request", "give a code_challenge of PKCE, with code_challenge_method S256")
		return
	}
	if a.Resource = o.resourceOf(c.ID, q.Get("resource")); a.Resource == "" {
		want := o.resource
		if c.ID == cliClientID {
			want = o.apiResource
		}
		fail("invalid_target", "the resource of this client is "+want)
		return
	}
	if a.Scope = requestedScope(q.Get("scope")); a.Scope == "" {
		fail("invalid_scope", "give acron:read or acron:write")
		return
	}
	// The person: a login of the OIDC provider in this browser. Else log in
	// first, and come back to this request.
	email, ok := s.session(w, r)
	if !ok || email == "" {
		http.Redirect(w, r, oidcPath+"?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return
	}
	if s.roleOf == nil || s.roleOf(email) == "" {
		http.Error(w, email+" is not in server.users of acron", http.StatusForbidden)
		return
	}
	a.Scope = s.grantable(email, a.Scope, a.Resource)
	// Consented before to as much: the code at once. Write is asked for at
	// least once (decision: a write grant is never given unasked), and again
	// writeConsentTTL after the person last said yes.
	// A client of CIMD has a client_id all its copies share, which any
	// program of the machine may name: the page asks each time.
	prev, at, ok, err := o.st.OAuthConsent(r.Context(), email, c.ID)
	fresh := a.Scope != scopeWrite || o.now().Sub(at) < writeConsentTTL
	if err == nil && ok && (prev == scopeWrite || prev == a.Scope) && fresh && !sharedClient(c.ID) {
		// No page: the record tells that the consent was used, so that a
		// program of the machine opening the browser for a client is seen.
		if s.giveCode(w, r, a, email) {
			s.record(r.Context(), Identity{Kind: KindUser, Name: email, Role: s.roleOf(email), Session: true}, "grant_mcp_reuse", "client:"+c.ID, http.StatusOK)
		}
		return
	}
	a.Exp = o.now().Add(authRequestTTL).Unix()
	cookie, _ := r.Cookie(s.cookie)
	// The sealed request is of this login only: the page of another
	// browser cannot be posted with it.
	a.Session = s.csrfOf(cookie.Value)
	s.consentPage(w, r, c, a, email, q.Get("scope"), cookie.Value)
}

// consentPage asks the person whether to let the client in.
func (s *Server) consentPage(w http.ResponseWriter, r *http.Request, c store.OAuthClient, a authRequest, email, asked, session string) {
	ja := strings.HasPrefix(r.Header.Get("Accept-Language"), "ja")
	tr := func(jp, en string) string {
		if ja {
			return jp
		}
		return en
	}
	u, _ := url.Parse(a.RedirectURI)
	// Who names the program: the client itself when it registered, or the
	// host of its document (CIMD), which the operator listed.
	nameLabel, name := tr("プログラム（自分で名乗った名前）", "Program (the name it gave)"), c.Name
	remember := tr("許可すると、このプログラムとこの権限は覚えておき、次からは聞きません（書き換えは 7 日たったら聞き直します）。",
		"If you allow it, acron remembers the program and the access, and does not ask again (for changes, it asks again after 7 days).")
	what := tr("次のプログラムが、あなたとして acron の MCP を使おうとしています。", "This program asks to use the MCP of acron as you.")
	if a.Resource == store.OAuthAPI {
		what = tr("次のプログラムが、あなたとして acron の REST API を使おうとしています（手元の acron の CLI から、サーバーの acron を操作します）。",
			"This program asks to use the REST API of acron as you (the CLI of acron on your machine, to work with the acron of the server).")
	}
	if c.ID == cliClientID {
		nameLabel = tr("プログラム（acron に組み込みのクライアント）", "Program (the client acron knows)")
		remember = tr("このプログラムの ID は、acron のどのコピーにも共通で、あなたのマシンのほかのプログラムも名乗れるので、毎回聞きます。`acron login` を実行したのがあなたであることを確かめてから許可してください。",
			"The ID of this program is the same for every copy of acron, and other programs of your machine may give it too, so acron asks each time. Allow it only if you ran acron login.")
	} else if isCIMD(c.ID) {
		host := c.ID
		if v, err := url.Parse(c.ID); err == nil {
			host = v.Host
		}
		nameLabel = tr("プログラム（"+host+" の文書による名前）", "Program (the name by the document at "+host+")")
		remember = tr("このプログラムの ID は、同じプログラムのどのコピーにも共通で、あなたのマシンのほかのプログラムも名乗れるので、毎回聞きます。",
			"The ID of this program is the same for every copy of it, and other programs of your machine may give it too, so acron asks each time.")
	}
	access := tr("見るだけ（ジョブ、実行の履歴と出力、待ち行列）", "read only (jobs, runs and their output, the queue)")
	if a.Scope == scopeWrite {
		access = tr("見ることに加えて、作る・変える・消す・実行する", "read, and create, change, delete and run")
	}
	note := ""
	if requestedScope(asked) == scopeWrite && a.Scope != scopeWrite && a.Resource != store.OAuthAPI {
		note = `<p class="note">` + tr("書き換えを求めていますが、あなたが MCP で出来るのは見ることだけなので、見るだけを許します（server.users と server.mcp）。",
			"It asks to change, but over MCP you may only read, so it gets read only (server.users and server.mcp).") + `</p>`
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// No form-action: the browser follows the redirect to the client on the
	// loopback after the form, which form-action would stop.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	e := html.EscapeString
	fmt.Fprintf(w, `<!doctype html><html lang="%s"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>acron</title>
<style>body{font:15px/1.6 system-ui,sans-serif;max-width:560px;margin:48px auto;padding:0 16px;color:#1d1d1b;background:#f7f7f5}
.box{background:#fff;border:1px solid #e4e4df;border-radius:10px;padding:20px 24px}dt{color:#6b6b66;font-size:13px;margin-top:10px}dd{margin:0;font-weight:600;overflow-wrap:anywhere}
.note{color:#b3261e}button{font:inherit;padding:8px 18px;border-radius:8px;border:1px solid #c8c8c0;background:#fff;cursor:pointer;margin-right:8px}
button.ok{background:#1d1d1b;color:#fff;border-color:#1d1d1b}</style>
<div class="box"><h1 style="font-size:20px;margin:0 0 8px">%s</h1><p>%s</p>
<dl><dt>%s</dt><dd>%s</dd><dt>%s</dt><dd>%s</dd><dt>%s</dt><dd>%s</dd><dt>%s</dt><dd>%s</dd></dl>%s
<form method="post" action="/oauth/consent"><input type="hidden" name="request" value="%s"><input type="hidden" name="csrf" value="%s">
<p><button class="ok" name="decision" value="allow">%s</button><button name="decision" value="deny">%s</button></p></form>
<p style="color:#6b6b66;font-size:13px">%s</p></div>`,
		tr("ja", "en"), e(tr("acron へのアクセスの許可", "Allow access to acron")),
		e(what),
		e(nameLabel), e(name),
		e(tr("戻り先（あなたのマシンのプログラム）", "Back to (a program on your machine)")), e(u.Host),
		e(tr("あなた", "You")), e(email),
		e(tr("許すこと", "Access")), e(access), note,
		e(s.sealRequest(a)), e(s.csrfOf(session)),
		e(tr("許可する", "Allow")), e(tr("拒否する", "Deny")),
		e(remember))
}

// oauthConsentAnswer takes the answer of the page of consent (POST /oauth/consent).
func (s *Server) oauthConsentAnswer(w http.ResponseWriter, r *http.Request) {
	o := s.oauth
	if o == nil || s.oidc == nil {
		http.NotFound(w, r)
		return
	}
	if v := r.Header.Get("Origin"); v != "" && v != "null" && !strings.EqualFold(v, s.publicOrigin) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	email, ok := s.session(w, r)
	cookie, err := r.Cookie(s.cookie)
	if !ok || email == "" || err != nil || subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(s.csrfOf(cookie.Value))) != 1 {
		http.Error(w, "the page of consent is not of this login; start again from the program", http.StatusForbidden)
		return
	}
	a, ok := s.openRequest(r.PostForm.Get("request"))
	if ok && subtle.ConstantTimeCompare([]byte(a.Session), []byte(s.csrfOf(cookie.Value))) != 1 {
		http.Error(w, "the page of consent is not of this login; start again from the program", http.StatusForbidden)
		return
	}
	if !ok {
		http.Error(w, "the request is unknown or took too long; start again from the program", http.StatusBadRequest)
		return
	}
	if r.PostForm.Get("decision") != "allow" {
		s.redirectBack(w, r, a, url.Values{"error": {"access_denied"}, "error_description": {"the person denied it"}})
		return
	}
	// The person and their roles may have changed since the page.
	if s.roleOf == nil || s.roleOf(email) == "" {
		http.Error(w, email+" is not in server.users of acron", http.StatusForbidden)
		return
	}
	a.Scope = s.grantable(email, a.Scope, a.Resource)
	if err := o.st.SaveOAuthConsent(r.Context(), email, a.ClientID, a.Scope, o.now()); err != nil {
		http.Error(w, "cannot keep the consent", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "a person let an MCP client in", "email", email, "client", a.ClientID, "scope", a.Scope)
	// The record of operations tells who let which client in, and how far.
	action := "grant_mcp_read"
	if a.Resource == store.OAuthAPI {
		action = "grant_api_read"
	}
	if a.Scope == scopeWrite {
		action = strings.TrimSuffix(action, "read") + "write"
	}
	s.record(r.Context(), Identity{Kind: KindUser, Name: email, Role: s.roleOf(email), Session: true}, action, "client:"+a.ClientID, http.StatusOK)
	s.giveCode(w, r, a, email)
}

// dropCodes forgets the codes given and not exchanged of a person (email)
// and of a client (clientID), those given all matching, so that a code
// given just before they were taken back gives no tokens.
func (o *oauthServer) dropCodes(email, clientID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, v := range o.codes {
		if (email == "" || v.email == email) && (clientID == "" || v.clientID == clientID) {
			delete(o.codes, k)
		}
	}
}

// PruneOAuthPeople takes back the tokens and consents of the people not in
// server.users (SetRoles), so that a person taken out of it and put back
// later does not get their old tokens back. The daemon calls it at the
// start, when it reads server.users.
func (s *Server) PruneOAuthPeople(ctx context.Context) (int, error) {
	if s.oauth == nil {
		return 0, nil
	}
	fs, err := s.oauth.st.OAuthFamilies(ctx, time.Time{})
	if err != nil {
		return 0, err
	}
	n, gone := 0, map[string]bool{}
	for _, f := range fs {
		if gone[f.Email] || (s.roleOf != nil && s.roleOf(f.Email) != "") {
			continue
		}
		gone[f.Email] = true
		m, err := s.oauth.st.RevokeOAuth(ctx, f.Email, "", "")
		if err != nil {
			return n, err
		}
		n += m
	}
	return n, nil
}

// giveCode gives an authorization code and sends the browser back; false
// when it could not.
func (s *Server) giveCode(w http.ResponseWriter, r *http.Request, a authRequest, email string) bool {
	o := s.oauth
	code, err := randomHex(32)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return false
	}
	now := o.now()
	o.mu.Lock()
	for k, v := range o.codes {
		if now.After(v.exp) {
			delete(o.codes, k)
		}
	}
	full, mine := len(o.codes) >= maxAuthCodes, 0
	for _, v := range o.codes {
		if v.email == email {
			mine++
		}
	}
	full = full || mine >= maxAuthCodesPerPerson
	if !full {
		o.codes[sessionHash(code)] = authCode{clientID: a.ClientID, redirectURI: a.RedirectURI, challenge: a.Challenge, email: email, scope: a.Scope,
			resource: a.Resource, exp: now.Add(authCodeTTL)}
	}
	o.mu.Unlock()
	if full {
		http.Error(w, "too many logins at once; try again later", http.StatusServiceUnavailable)
		return false
	}
	s.redirectBack(w, r, a, url.Values{"code": {code}})
	return true
}

// tokenPair gives an access token and a refresh token of family: of a new
// authorization when parent is "", or for the refresh token of parent.
func (s *Server) tokenPair(ctx context.Context, w http.ResponseWriter, parent, family, email, clientID, scope, resource string) {
	o := s.oauth
	now := o.now()
	a, err1 := randomHex(32)
	rt, err2 := randomHex(32)
	if err := errors.Join(err1, err2); err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	// The refresh token names its family, so that it is known as reused
	// after the family forgot it (RotateOAuthTokens).
	access, refresh := accessTokenPrefix+a, refreshTokenPrefix+family+"_"+rt
	ts := []store.OAuthToken{
		{Hash: sessionHash(access), Kind: store.OAuthAccess, Family: family, Email: email, ClientID: clientID, Scope: scope, Resource: resource, CreatedAt: now, ExpiresAt: now.Add(accessTokenTTL)},
		{Hash: sessionHash(refresh), Kind: store.OAuthRefresh, Family: family, Email: email, ClientID: clientID, Scope: scope, Resource: resource, CreatedAt: now, ExpiresAt: now.Add(refreshTokenTTL)},
	}
	var err error
	if parent == "" {
		err = o.st.CreateOAuthTokens(ctx, now, maxFamiliesPerPerson, ts...)
	} else {
		// The family may have been taken back since the refresh token was
		// used (another use of it, a revocation): then give nothing.
		err = o.st.RotateOAuthTokens(ctx, now, parent, ts...)
	}
	switch {
	case errors.Is(err, store.ErrOAuthTokenReused):
		slog.WarnContext(ctx, "the tokens of an MCP client were taken back during a refresh; none are given", "client", clientID)
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token was taken back")
		return
	case err != nil:
		oauthError(w, http.StatusInternalServerError, "server_error", "cannot keep the tokens")
		return
	}
	o.st.TouchOAuthClient(ctx, clientID, now)
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(accessTokenTTL / time.Second),
		"refresh_token": refresh, "scope": scope})
}

// oauthToken exchanges a code or a refresh token for tokens (POST /oauth/token).
func (s *Server) oauthToken(w http.ResponseWriter, r *http.Request) {
	o := s.oauth
	if o == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "bad form")
		return
	}
	f := r.PostForm
	switch f.Get("grant_type") {
	case "authorization_code":
		o.mu.Lock()
		c, ok := o.codes[sessionHash(f.Get("code"))]
		delete(o.codes, sessionHash(f.Get("code")))
		o.mu.Unlock()
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		switch {
		case !ok || o.now().After(c.exp):
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the code is unknown, used or expired")
		case c.clientID != f.Get("client_id") || c.redirectURI != f.Get("redirect_uri"):
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the code was given to another client or redirect_uri")
		case subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(c.challenge)) != 1:
			oauthError(w, http.StatusBadRequest, "invalid_grant", "code_verifier does not match the code_challenge")
		case f.Get("resource") != "" && strings.TrimRight(f.Get("resource"), "/") != o.resourceURL(c.resource):
			oauthError(w, http.StatusBadRequest, "invalid_target", "the resource of the code is "+o.resourceURL(c.resource))
		case s.effectiveRole(c.email, c.scope, c.resource) == "":
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the person is not in server.users")
		default:
			family, err := randomHex(16)
			if err != nil {
				oauthError(w, http.StatusInternalServerError, "server_error", err.Error())
				return
			}
			s.tokenPair(r.Context(), w, "", family, c.email, c.clientID, c.scope, c.resource)
		}
	case "refresh_token":
		t, ok, err := o.st.UseOAuthRefreshToken(r.Context(), sessionHash(f.Get("refresh_token")), familyOf(f.Get("refresh_token")), o.now())
		switch {
		case errors.Is(err, store.ErrOAuthTokenReused):
			slog.WarnContext(r.Context(), "a refresh token of an MCP client was used again; its tokens are taken back", "client", f.Get("client_id"))
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token was used already")
		case err != nil:
			oauthError(w, http.StatusInternalServerError, "server_error", "cannot read the tokens")
		case !ok:
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token is unknown or expired")
		case t.ClientID != f.Get("client_id"):
			o.st.RevokeOAuthToken(r.Context(), t.Hash, "")
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token was given to another client")
		case s.effectiveRole(t.Email, t.Scope, t.Resource) == "":
			o.st.RevokeOAuthToken(r.Context(), t.Hash, "")
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the person is not in server.users")
		default:
			// A narrower scope may be asked for, never a wider one.
			scope := t.Scope
			if v := f.Get("scope"); v != "" {
				if asked := requestedScope(v); asked == scopeRead {
					scope = scopeRead
				} else if asked != t.Scope {
					oauthError(w, http.StatusBadRequest, "invalid_scope", "a refresh token gives no more than its scope")
					return
				}
			}
			s.tokenPair(r.Context(), w, t.Hash, t.Family, t.Email, t.ClientID, scope, t.Resource)
		}
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "give authorization_code or refresh_token")
	}
}

// familyOf reads the family a refresh token names (tokenPair); "" for a
// token given before they named it, or not a refresh token.
func familyOf(token string) string {
	v, ok := strings.CutPrefix(token, refreshTokenPrefix)
	if !ok {
		return ""
	}
	family, _, ok := strings.Cut(v, "_")
	if !ok || len(family) != 32 || strings.Trim(family, "0123456789abcdef") != "" {
		return ""
	}
	return family
}

// oauthRevoke takes back a token with its family (POST /oauth/revoke, RFC 7009):
// 200 whatever the token was.
func (s *Server) oauthRevoke(w http.ResponseWriter, r *http.Request) {
	o := s.oauth
	if o == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "bad form")
		return
	}
	if t := r.PostForm.Get("token"); t != "" {
		// A client takes back only its tokens (RFC 7009 2.1): a public
		// client names itself by client_id.
		if err := o.st.RevokeOAuthToken(r.Context(), sessionHash(t), r.PostForm.Get("client_id")); err != nil {
			oauthError(w, http.StatusInternalServerError, "server_error", "cannot take back the token")
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}

// oauthIdentity is who an access token of acron is of, on path: the person,
// with the role of the token (effectiveRole). A token is taken only on the
// paths of its resource (resourcePath): a token of the MCP on /mcp, one of
// the REST API on it; elsewhere it is none (Kind ""). limited is a person
// who could change with a token of acron:write: a change gets 403
// insufficient_scope, so that the client asks again.
func (s *Server) oauthIdentity(ctx context.Context, token, path string) (id Identity, limited bool, err error) {
	o := s.oauth
	t, ok, err := o.st.OAuthAccessToken(ctx, sessionHash(token), o.now())
	if err != nil || !ok || !resourcePath(t.Resource, path) {
		return Identity{}, false, err
	}
	role := s.effectiveRole(t.Email, t.Scope, t.Resource)
	if role == "" {
		// Not in server.users: the family goes, as on a refresh.
		if err := o.st.RevokeOAuthToken(ctx, t.Hash, ""); err != nil {
			return Identity{}, false, err
		}
		return Identity{Kind: KindOAuth, Name: t.Email}, false, nil
	}
	limited = role == store.RoleRead && s.effectiveRole(t.Email, scopeWrite, t.Resource) == store.RoleWrite
	return Identity{Kind: KindOAuth, Name: t.Email, Role: role}, limited, nil
}

// resourcePath reports whether a token for resource is taken on path: one of
// the MCP on /mcp only; one of the REST API on /api/..., the record of
// operations (/audit) and /whoami, which the CLI uses.
func resourcePath(resource, path string) bool {
	if resource == store.OAuthAPI {
		return strings.HasPrefix(path, "/api/") || path == "/audit" || path == "/whoami"
	}
	return path == "/mcp"
}

// oauthTokenOf tells a token of the authorization server by its prefix.
func oauthTokenOf(bearer string) bool { return strings.HasPrefix(bearer, accessTokenPrefix) }
