// Package server builds the HTTP handler of the daemon: the REST API, the MCP
// endpoint and the dashboard, behind a token check.
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"

	gendaemon "github.com/ikawaha/acron/gen/daemon"
	gendaemonsvr "github.com/ikawaha/acron/gen/http/daemon/server"
	genjobssvr "github.com/ikawaha/acron/gen/http/jobs/server"
	genjobs "github.com/ikawaha/acron/gen/jobs"
	mcpjobssvr "github.com/ikawaha/acron/gen/jsonrpc/mcp_jobs/server"
	mcpjobs "github.com/ikawaha/acron/gen/mcp_jobs"
	"github.com/ikawaha/acron/internal/localsock"
	"github.com/ikawaha/acron/internal/service"
	"github.com/ikawaha/acron/internal/store"
)

//go:embed web/index.html
var indexHTML []byte

//go:embed web/app.js
var appJS []byte

// i18nJS holds the English texts of the dashboard, served before app.js in
// the same script.
//
//go:embed web/i18n.js
var i18nJS []byte

// iconSVG is the icon of acron, the icon of the page in the browser.
//
//go:embed web/icon.svg
var iconSVG []byte

// logoSVG is the rabbit of the icon alone, before the name in the headers
// of the page.
//
//go:embed web/logo.svg
var logoSVG []byte

// cookieName is the cookie of the dashboard, holding a session; the port
// of the daemon follows it (see sessionCookie).
const cookieName = "acron_session"

// oldCookieName is the cookie of the dashboard of older versions, which held
// the token itself; it is cleared on login.
const oldCookieName = "acron_token"

// sessionTTL is how long a session of the dashboard lasts unused: each use
// moves its end to sessionTTL later (at most once in sessionRenew).
const (
	sessionTTL   = 30 * 24 * time.Hour
	sessionRenew = time.Hour
)

// Sessions keeps the sessions of the dashboard, by the hash of their value.
type Sessions interface {
	CreateSession(ctx context.Context, hash, email string, now, exp time.Time) error
	Session(ctx context.Context, hash string, now time.Time) (exp time.Time, email string, ok bool, err error)
	ExtendSession(ctx context.Context, hash string, exp time.Time) error
	DeleteSession(ctx context.Context, hash string) error
	DeleteSessions(ctx context.Context, now time.Time) (int, error)
}

// csrfHeader must be sent with requests that change something when they are
// authenticated by the cookie, so that other sites cannot make the browser send them.
const csrfHeader = "X-Acron-Request"

// MaxBodyBytes is the largest body of a request to the daemon (a job with
// its prompt, an MCP message).
const MaxBodyBytes = 8 << 20

// limitBody refuses to read more than MaxBodyBytes of a request body.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > MaxBodyBytes {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// Server holds the handlers of the daemon: one for the TCP address (the
// dashboard, and the API for clients with the token) and one for the socket
// of the data directory (the CLI and the MCP relay of the same user).
type Server struct {
	api      *http.ServeMux
	token    string
	addr     string
	codes    *loginCodes
	sessions Sessions
	// cookie is the name of the cookie of a session; see sessionCookie.
	cookie string
	// tcpMCP is when an MCP request with the token last came to the TCP
	// address (Unix nanoseconds, 0 for never).
	tcpMCP atomic.Int64
	// name is the name of the daemon, for GET /instance; see SetName.
	name string
	// oidc logs the people in with an OpenID Connect provider; nil for
	// none. See SetOIDC.
	oidc *oidcLogin
	// oauth is the authorization server of the MCP; nil for none. See
	// SetOAuth.
	oauth *oauthServer
	// health tells whether the daemon works, for GET /healthz; see SetHealth.
	health func(context.Context) error
	// shutdown stops the daemon, for POST /local/shutdown; see SetShutdown.
	shutdown func()
	// keys are the API keys of the clients of a server; see SetAPIKeys.
	keys APIKeys
	// The server mode (see SetPublic): the host and the origin the people
	// and the clients reach the daemon at, and whether over HTTPS.
	publicHost, publicOrigin string
	secure                   bool
	// alb checks the people the load balancer logged in, and roleOf gives
	// their role; see SetUsers.
	alb    *albVerifier
	roleOf func(email string) string
	// audit records the operations; see SetAudit.
	audit Auditor
}

// SetUsers makes the daemon take the people that the load balancer of AWS
// of signer, in region, logged in with OIDC, with the role roleOf gives
// their e-mail address (none, "", keeps them out).
func (s *Server) SetUsers(region, signer string, roleOf func(email string) string) {
	s.alb, s.roleOf = newALBVerifier(region, signer), roleOf
}

// SetRoles sets the role of the people by their e-mail address (none, "",
// keeps them out), however they log in: through the load balancer or with
// the OIDC provider (SetOIDC).
func (s *Server) SetRoles(roleOf func(email string) string) { s.roleOf = roleOf }

// SetAPIKeys sets the API keys the TCP address takes besides the token, with
// their roles, and that the socket manages (/local/keys).
func (s *Server) SetAPIKeys(k APIKeys) { s.keys = k }

// SetPublic puts the daemon in server mode: it takes requests for host (and
// the dashboard from origin) too, as a proxy in front of it passes them, and
// its cookies are sent over HTTPS only when secure.
func (s *Server) SetPublic(host, origin string, secure bool) {
	s.publicHost, s.publicOrigin, s.secure = strings.ToLower(host), origin, secure
	// Over HTTPS, the cookie of the session is of this host only: one set
	// by another host of the site (__Host-: Secure, Path=/, no Domain)
	// cannot be taken for it.
	if secure && !strings.HasPrefix(s.cookie, hostPrefix) {
		s.cookie = hostPrefix + s.cookie
	}
}

// hostPrefix and securePrefix are the prefixes of the names of the cookies
// over HTTPS (RFC 6265bis 4.1.3): the browsers take them only Secure, and
// with __Host- only of this host and for all its paths.
const (
	hostPrefix   = "__Host-"
	securePrefix = "__Secure-"
)

// SetShutdown sets what POST /local/shutdown does: stop the daemon as a
// signal does. Only the socket serves it, as the service manager of Windows
// (a task at logon) stops a process by killing it.
func (s *Server) SetShutdown(f func()) { s.shutdown = f }

// SetHealth sets what GET /healthz asks: f returns nil when the daemon
// works, or an error of one word that tells why not.
func (s *Server) SetHealth(f func(context.Context) error) { s.health = f }

// SetName sets the name of the daemon (name in config.yaml), which GET
// /instance tells the dashboard before it logs in.
func (s *Server) SetName(name string) { s.name = name }

// instance tells which daemon this is, without authentication, for the
// dashboard to show (also on the page that tells how to log in): only the
// name the user gave it, nothing of its data.
func (s *Server) instance(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	// oidc names the provider the people log in with ("" for none), for the
	// button of the page before the login.
	json.NewEncoder(w).Encode(map[string]string{"name": s.name, "oidc": s.oidcName()})
}

// healthz answers 200 ok when the daemon works, or 503 with one word that
// tells why not. It asks for no token, so it tells nothing else.
func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if s.health != nil {
		if err := s.health(r.Context()); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintln(w, err.Error())
			return
		}
	}
	fmt.Fprintln(w, "ok")
}

// New builds the handlers. addr is the address the daemon listens on, used
// to refuse requests for other hosts (DNS rebinding); sessions keeps the
// logins of the dashboard.
func New(svc genjobs.Service, token, addr string, sessions Sessions) *Server {
	mux := goahttp.NewMuxer()
	eh := func(ctx context.Context, w http.ResponseWriter, err error) {
		slog.ErrorContext(ctx, "request failed", "error", err)
	}
	// The endpoints check the role of the identity of each call (access):
	// the REST API and the MCP tools both go through them.
	genjobssvr.Mount(mux, genjobssvr.New(genjobs.NewEndpoints(svc, access{}), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, eh, nil))
	mcpEndpoints := mcpjobs.NewEndpoints(mcpjobs.NewMCPAdapter(genjobs.NewEndpoints(svc, access{}), &mcpjobs.MCPAdapterOptions{ErrorMapper: mcpError}))
	mcpEndpoints.ToolsCall = mcpWriteGate(mcpEndpoints.ToolsCall)
	mcpjobssvr.Mount(mux, mcpjobssvr.New(mcpEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, eh))

	s := &Server{token: token, addr: addr, codes: newLoginCodes(), sessions: sessions, cookie: sessionCookie(addr)}
	// What the daemon tells of itself: who a request is from.
	gendaemonsvr.Mount(mux, gendaemonsvr.New(gendaemon.NewEndpoints(daemonService{}, daemonAccess{}), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, eh, nil))

	api := http.NewServeMux()
	api.Handle("/api/", mux)
	// Who the request is from, and the record of operations, are not to be
	// kept by a cache.
	noStore := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
	api.Handle("/whoami", noStore)
	api.Handle("/audit", noStore)
	// Requests from MCP clients are marked, so that list gives them a
	// smaller page by default.
	api.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(service.WithMCP(r.Context())))
	}))
	s.api = api
	return s
}

// Handler is the handler of the TCP address.
func (s *Server) Handler() http.Handler {
	root := http.NewServeMux()
	root.Handle("/", s.api)
	root.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.api.ServeHTTP(w, r)
	}))
	root.HandleFunc("GET /login", s.login)
	root.HandleFunc("GET "+oidcPath, s.oidcStart)
	root.HandleFunc("GET "+oidcCallbackPath, s.oidcCallback)
	root.HandleFunc("GET /healthz", s.healthz)
	root.HandleFunc("GET /instance", s.instance)
	s.handleOAuth(root)
	root.HandleFunc("POST /logout", s.logout)
	root.HandleFunc("DELETE /local/sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" { // guard checked the token
			http.Error(w, "send the token: a session cannot end the others", http.StatusForbidden)
			return
		}
		s.deleteSessions(w, r)
	})
	handlePage(root)
	g := guardConfig{token: s.token, tcpToken: s.tcpToken(), addr: s.addr,
		// The token of the data directory over TCP to /mcp is what a
		// registration of an older acron sends: tell of it (mcp_over_tcp).
		tokenRefused: func(r *http.Request) {
			if r.URL.Path == "/mcp" {
				s.tcpMCP.Store(time.Now().UnixNano())
			}
		}, session: s.session, keys: s.keys,
		publicHost: s.publicHost, publicOrigin: s.publicOrigin, alb: s.alb, roleOf: s.roleOf,
		refused: func(r *http.Request, id Identity) {
			if action, target, ok := auditAction(r); ok {
				s.record(r.Context(), id, action, target, http.StatusForbidden)
				return
			}
			slog.WarnContext(r.Context(), "a request refused before an operation", "who", id.Kind+":"+id.Name, "role", id.Role, "method", r.Method, "path", r.URL.Path, "status", http.StatusForbidden)
		}}
	if s.oauth != nil {
		g.oauthIdentity, g.challenge = s.oauthIdentity, s.oauth.challenge
	}
	return guard(limitBody(s.audited(root, false)), g)
}

// handlePage serves the page of the dashboard and its script: on the TCP
// address, and on the socket for the app of acron, whose window shows the
// page through it.
func handlePage(root *http.ServeMux) {
	root.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// Inline styles stay (the page writes style attributes); scripts
		// come only from /app.js.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Write(indexHTML)
	})
	root.HandleFunc("GET /app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Write(i18nJS)
		w.Write(appJS)
	})
	root.HandleFunc("GET /icon.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "max-age=86400")
		w.Write(iconSVG)
	})
	root.HandleFunc("GET /logo.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "max-age=86400")
		w.Write(logoSVG)
	})
}

// tcpToken reports whether the TCP address takes the token of the data
// directory (Authorization: Bearer, /login?token=). It does only where
// there is no socket for the CLI (not macOS, Linux or Windows), and never
// in server mode: the token is for this machine, bound to the data
// directory that only the user of the daemon reads.
func (s *Server) tcpToken() bool { return !localsock.Supported && s.publicHost == "" }

// LastTCPMCP is when an MCP client last sent a request with the token to
// the TCP address, as the registration of an older acron (HTTP with the
// token in a header) does; zero for never. The address refuses it.
func (s *Server) LastTCPMCP() time.Time {
	if n := s.tcpMCP.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

// LocalHandler is the handler of the socket. It asks for no token: the
// socket takes only the connections of the user who runs the daemon. It also
// gives the codes that `acron ui` opens the dashboard with, and the page of
// the dashboard, which the app of acron shows.
func (s *Server) LocalHandler() http.Handler {
	root := http.NewServeMux()
	root.Handle("/", s.api)
	handlePage(root)
	root.HandleFunc("POST /local/login-code", func(w http.ResponseWriter, r *http.Request) {
		code, err := s.codes.issue(time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// The URL of the dashboard too, for acron ui: the client knows the
		// data directory (the socket), not always the address.
		json.NewEncoder(w).Encode(map[string]any{"code": code, "expires_in": int(loginCodeTTL / time.Second), "url": "http://" + s.addr})
	})
	root.HandleFunc("DELETE /local/sessions", s.deleteSessions)
	s.handleKeys(root)
	s.handleOAuthTokens(root)
	root.HandleFunc("POST /local/shutdown", func(w http.ResponseWriter, r *http.Request) {
		if s.shutdown == nil {
			http.Error(w, "not available", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		s.shutdown()
	})
	root.HandleFunc("GET /healthz", s.healthz)
	root.HandleFunc("GET /instance", s.instance)
	return limitBody(s.audited(root, true))
}

// guard refuses requests for other hosts and, but for the dashboard page,
// its script and /login, requests without the token (Authorization: Bearer)
// or a session of the dashboard (the cookie, checked by session). A request
// with the cookie that changes something needs the csrfHeader and, when the
// browser tells its Origin, the origin of the dashboard. Every response
// tells the browser not to frame the page, send no Referer, and not to guess
// types.
func guard(next http.Handler, g guardConfig) http.Handler {
	hosts := allowedHosts(g.addr)
	if g.publicHost != "" {
		hosts[g.publicHost] = true
	}
	// origin reports whether o is the origin of the dashboard.
	origin := func(o string) bool {
		if g.publicOrigin != "" && strings.EqualFold(o, g.publicOrigin) {
			return true
		}
		h, ok := strings.CutPrefix(o, "http://")
		return ok && hosts[strings.ToLower(h)]
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		// The health check of a load balancer names the target by its
		// address (Host: 10.0.1.23:7319), not by server.url: in server
		// mode, any host may read /healthz, which tells one word and
		// nothing of the data.
		if g.publicHost != "" && r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			next.ServeHTTP(w, r)
			return
		}
		if !hosts[strings.ToLower(r.Host)] {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "/login" || r.URL.Path == "/app.js" || r.URL.Path == "/icon.svg" || r.URL.Path == "/logo.svg" || r.URL.Path == "/healthz" || r.URL.Path == "/instance" ||
			r.URL.Path == oidcPath || r.URL.Path == oidcCallbackPath || oauthPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		var id Identity
		// limited is an OAuth token of a person who could change over MCP
		// with a wider scope (see oauthIdentity).
		limited := false
		// cookie tells that the browser sends the identity by itself (a
		// cookie of the dashboard or of the load balancer): then a change
		// needs the csrfHeader, and the origin of the dashboard.
		cookie := false
		if data := r.Header.Get(albHeader); data != "" && g.alb != nil {
			email, err := g.alb.verify(r.Context(), data)
			if err != nil {
				slog.WarnContext(r.Context(), "a request with an identity of the load balancer that is not good", "error", err)
				http.Error(w, "unauthorized: "+err.Error(), http.StatusUnauthorized)
				return
			}
			role := g.roleOf(email)
			if role == "" {
				http.Error(w, fmt.Sprintf("forbidden: %s is not in server.users of acron", email), http.StatusForbidden)
				return
			}
			id = Identity{Kind: KindUser, Name: email, Role: role}
			cookie = true
		} else if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && g.oauthIdentity != nil && oauthTokenOf(bearer) {
			// An access token of acron: for /mcp only (its resource).
			got, isLimited, err := g.oauthIdentity(r.Context(), bearer, r.URL.Path)
			switch {
			case err != nil:
				slog.ErrorContext(r.Context(), "read an OAuth token", "error", err)
				http.Error(w, "cannot read the tokens", http.StatusInternalServerError)
				return
			case got.Kind == "":
				if r.URL.Path == "/mcp" {
					w.Header().Set("WWW-Authenticate", g.challenge("invalid_token", ""))
				} else {
					w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				}
				http.Error(w, "invalid token: an access token of acron is for the MCP (/mcp) or for the REST API (acron login), and this one is unknown, expired, or for the other", http.StatusUnauthorized)
				return
			case got.Role == "":
				http.Error(w, fmt.Sprintf("forbidden: %s is not in server.users of acron", got.Name), http.StatusForbidden)
				return
			}
			id, limited = got, isLimited
		} else if ok {
			switch {
			case equal(bearer, g.token) && !g.tcpToken:
				// The token is for this machine, over the socket: it is
				// bound to the data directory, which only its user reads.
				if g.tokenRefused != nil {
					g.tokenRefused(r)
				}
				http.Error(w, "unauthorized: the token of the data directory is taken only over the socket on the machine of the daemon (the CLI, acron mcp serve); register Claude Code again with `acron mcp -add`", http.StatusUnauthorized)
				return
			case equal(bearer, g.token):
				id = Identity{Kind: KindToken, Name: "default", Role: store.RoleWrite}
			case g.keys != nil:
				name, role, found, err := g.keys.APIKeyRole(r.Context(), sessionHash(bearer), time.Now())
				if err != nil {
					slog.ErrorContext(r.Context(), "read an API key", "error", err)
					http.Error(w, "cannot read the API keys", http.StatusInternalServerError)
					return
				}
				if found {
					id = Identity{Kind: KindKey, Name: name, Role: role}
				}
			}
			if id.Kind == "" {
				http.Error(w, "invalid token", http.StatusUnauthorized)
				return
			}
		} else if email, ok := g.session(w, r); ok {
			id = Identity{Kind: KindSession, Name: "dashboard", Role: store.RoleWrite}
			if email != "" {
				// A person of the OIDC provider: the role is looked up at
				// each request, so that one taken out of server.users is out.
				role := ""
				if g.roleOf != nil {
					role = g.roleOf(email)
				}
				if role == "" {
					http.Error(w, fmt.Sprintf("forbidden: %s is not in server.users of acron", email), http.StatusForbidden)
					return
				}
				id = Identity{Kind: KindUser, Name: email, Role: role, Session: true}
			}
			cookie = true
		} else {
			w.Header().Set("WWW-Authenticate", `Bearer realm="acron"`)
			if g.challenge != nil && r.URL.Path == "/mcp" {
				// Where an MCP client finds how to log in (RFC 9728).
				w.Header().Set("WWW-Authenticate", g.challenge("", scopeRead))
			}
			http.Error(w, "unauthorized: run `acron ui` to open the dashboard", http.StatusUnauthorized)
			return
		}
		if cookie && r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get(csrfHeader) == "" {
				http.Error(w, "missing "+csrfHeader+" header", http.StatusForbidden)
				return
			}
			if o := r.Header.Get("Origin"); o != "" && !origin(o) {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}
		// The methods of the jobs service (the REST API and the MCP tools)
		// check the role themselves (access); the other requests that
		// change something need the role write here.
		if id.Role != store.RoleWrite && needsWrite(r) {
			if g.refused != nil {
				g.refused(r, id)
			}
			http.Error(w, fmt.Sprintf("forbidden: %s %q has the role %s, which only reads", id.Kind, id.Name, id.Role), http.StatusForbidden)
			return
		}
		id.Limited = limited
		next.ServeHTTP(w, r.WithContext(WithIdentity(r.Context(), id)))
	})
}

// session reports whether the request has the cookie of a session that is
// not expired, and moves the end of the session to sessionTTL later (also
// in the cookie) when it was set more than sessionRenew ago.
func (s *Server) session(w http.ResponseWriter, r *http.Request) (string, bool) {
	c, err := r.Cookie(s.cookie)
	if err != nil || c.Value == "" {
		return "", false
	}
	now := time.Now()
	hash := sessionHash(c.Value)
	exp, email, ok, err := s.sessions.Session(r.Context(), hash, now)
	if err != nil {
		slog.ErrorContext(r.Context(), "read a session", "error", err)
		return "", false
	}
	if !ok {
		return "", false
	}
	if next := now.Add(sessionTTL); next.Sub(exp) >= sessionRenew {
		if err := s.sessions.ExtendSession(r.Context(), hash, next); err != nil {
			slog.ErrorContext(r.Context(), "extend a session", "error", err)
		} else {
			s.setSessionCookie(w, c.Value, sessionTTL)
		}
	}
	return email, true
}

// login starts a session of the dashboard from the code (or the token) in
// the URL that `acron ui` opens, and redirects to the dashboard without it.
// A code is good for one use within a minute, so that one seen in the
// arguments of the browser, or sent to another process on the port, is of
// no use later. The cookie holds the session, not the token: a session ends
// unused after sessionTTL, at a logout, or with `acron ui -logout`.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ok := false
	if c := q.Get("code"); c != "" {
		ok = s.codes.redeem(c, time.Now())
	} else if t := q.Get("token"); t != "" && s.tcpToken() {
		ok = equal(t, s.token)
	}
	if !ok {
		http.Error(w, "invalid or expired login; run `acron ui` again", http.StatusUnauthorized)
		return
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	value := hex.EncodeToString(b)
	now := time.Now()
	if err := s.sessions.CreateSession(r.Context(), sessionHash(value), "", now, now.Add(sessionTTL)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.setSessionCookie(w, value, sessionTTL)
	http.SetCookie(w, &http.Cookie{Name: oldCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// deleteSessions ends all the sessions of the dashboard (`acron ui -logout`):
// on the socket, or on the TCP address with the token (as on Windows), not
// with a session.
func (s *Server) deleteSessions(w http.ResponseWriter, r *http.Request) {
	n, err := s.sessions.DeleteSessions(r.Context(), time.Now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"deleted": n})
}

// logout ends the session of the request.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(s.cookie); err == nil {
		if err := s.sessions.DeleteSession(r.Context(), sessionHash(c.Value)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	s.setSessionCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setSessionCookie(w http.ResponseWriter, value string, ttl time.Duration) {
	maxAge := -1
	if ttl > 0 {
		maxAge = int(ttl / time.Second)
	}
	http.SetCookie(w, &http.Cookie{Name: s.cookie, Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: maxAge, Secure: s.secure})
}

// sessionHash is what the store keeps of a session: its SHA-256, so that a
// copy of the database does not log anyone in.
func sessionHash(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}

// sessionCookie is the name of the cookie of a session for the daemon on
// addr: cookieName and the port. A browser sends a cookie to every port of
// the host, so two daemons on one machine (each with its data directory and
// port) would replace each other's session under one name, and a login to
// one would log out of the other.
func sessionCookie(addr string) string {
	if _, port, err := net.SplitHostPort(addr); err == nil && port != "" {
		return cookieName + "_" + port
	}
	return cookieName
}

func allowedHosts(addr string) map[string]bool {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		port = ""
	}
	hosts := map[string]bool{}
	for _, h := range []string{"127.0.0.1", "localhost", "[::1]"} {
		hosts[h+":"+port] = true
	}
	if host, _, err := net.SplitHostPort(addr); err == nil && host != "" {
		hosts[strings.ToLower(net.JoinHostPort(host, port))] = true
	}
	return hosts
}

func equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// errMCPFailed is what MCP clients see of an unexpected error, which is logged instead.
var errMCPFailed = errors.New("the request failed; see the acron daemon log")

// mcpError passes the errors of the design (not found, conflict, ...) to MCP
// clients as they are, and hides the others.
func mcpError(err error) error {
	var se *goa.ServiceError
	if errors.As(err, &se) && !se.Fault {
		return err
	}
	slog.Error("MCP request failed", "error", err)
	return errMCPFailed
}
