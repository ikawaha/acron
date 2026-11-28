// Package server builds the HTTP handler of the daemon: the REST API, the MCP
// endpoint and the dashboard, behind a token check.
package server

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"

	genjobssvr "github.com/ikawaha/acron/gen/http/jobs/server"
	genjobs "github.com/ikawaha/acron/gen/jobs"
	mcpjobssvr "github.com/ikawaha/acron/gen/jsonrpc/mcp_jobs/server"
	mcpjobs "github.com/ikawaha/acron/gen/mcp_jobs"
	"github.com/ikawaha/acron/internal/service"
)

//go:embed web/index.html
var indexHTML []byte

// cookieName is the cookie of the dashboard, holding the token.
const cookieName = "acron_token"

// csrfHeader must be sent with requests that change something when they are
// authenticated by the cookie, so that other sites cannot make the browser send them.
const csrfHeader = "X-Acron-Request"

// Server holds the handlers of the daemon: one for the TCP address (the
// dashboard, and the API for clients with the token) and one for the socket
// of the data directory (the CLI and the MCP relay of the same user).
type Server struct {
	api   *http.ServeMux
	token string
	addr  string
	codes *loginCodes
	// tcpMCP is when an MCP request with the token last came to the TCP
	// address (Unix nanoseconds, 0 for never).
	tcpMCP atomic.Int64
}

// New builds the handlers. addr is the address the daemon listens on, used
// to refuse requests for other hosts (DNS rebinding).
func New(svc genjobs.Service, token, addr string) *Server {
	mux := goahttp.NewMuxer()
	eh := func(ctx context.Context, w http.ResponseWriter, err error) {
		slog.ErrorContext(ctx, "request failed", "error", err)
	}
	genjobssvr.Mount(mux, genjobssvr.New(genjobs.NewEndpoints(svc), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, eh, nil))
	mcpEndpoints := mcpjobs.NewEndpoints(mcpjobs.NewMCPAdapter(genjobs.NewEndpoints(svc), &mcpjobs.MCPAdapterOptions{ErrorMapper: mcpError}))
	mcpjobssvr.Mount(mux, mcpjobssvr.New(mcpEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, eh))

	api := http.NewServeMux()
	api.Handle("/api/", mux)
	// Requests from MCP clients are marked, so that list gives them a
	// smaller page by default.
	api.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(service.WithMCP(r.Context())))
	}))
	return &Server{api: api, token: token, addr: addr, codes: newLoginCodes()}
}

// Handler is the handler of the TCP address.
func (s *Server) Handler() http.Handler {
	root := http.NewServeMux()
	root.Handle("/", s.api)
	root.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			s.tcpMCP.Store(time.Now().UnixNano())
		}
		s.api.ServeHTTP(w, r)
	}))
	root.HandleFunc("GET /login", loginHandler(s.token, s.codes))
	root.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		w.Write(indexHTML)
	})
	return guard(root, s.token, s.addr)
}

// LastTCPMCP is when an MCP client last sent a request with the token to
// the TCP address, as the registration of an older acron (HTTP with the
// token in a header) does; zero for never.
func (s *Server) LastTCPMCP() time.Time {
	if n := s.tcpMCP.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

// LocalHandler is the handler of the socket. It asks for no token: the
// socket takes only the connections of the user who runs the daemon. It also
// gives the codes that `acron ui` opens the dashboard with.
func (s *Server) LocalHandler() http.Handler {
	root := http.NewServeMux()
	root.Handle("/", s.api)
	root.HandleFunc("POST /local/login-code", func(w http.ResponseWriter, r *http.Request) {
		code, err := s.codes.issue(time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"code": code, "expires_in": int(loginCodeTTL / time.Second)})
	})
	return root
}

// guard refuses requests for other hosts and, but for the dashboard page and
// /login, requests without the token (Authorization: Bearer, or the cookie).
func guard(next http.Handler, token, addr string) http.Handler {
	hosts := allowedHosts(addr)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hosts[strings.ToLower(r.Host)] {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "/login" {
			next.ServeHTTP(w, r)
			return
		}
		if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			if !equal(bearer, token) {
				http.Error(w, "invalid token", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie(cookieName); err == nil && equal(c.Value, token) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get(csrfHeader) == "" {
				http.Error(w, "missing "+csrfHeader+" header", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="acron"`)
		http.Error(w, "unauthorized: run `acron ui` to open the dashboard, or send Authorization: Bearer <token>", http.StatusUnauthorized)
	})
}

// loginHandler sets the cookie from the code (or the token) in the URL that
// `acron ui` opens, and redirects to the dashboard without it. A code is
// good for one use within a minute, so that one seen in the arguments of the
// browser, or sent to another process on the port, is of no use later.
func loginHandler(token string, codes *loginCodes) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		ok := false
		if c := q.Get("code"); c != "" {
			ok = codes.redeem(c, time.Now())
		} else if t := q.Get("token"); t != "" {
			ok = equal(t, token)
		}
		if !ok {
			http.Error(w, "invalid or expired login; run `acron ui` again", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     cookieName,
			Value:    token,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			MaxAge:   400 * 24 * 60 * 60,
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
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
