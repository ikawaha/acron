// Package server builds the HTTP handler of the daemon: the REST API, the MCP
// endpoint and the dashboard, behind a token check.
package server

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"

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

// New builds the handler. addr is the address the daemon listens on, used to
// refuse requests for other hosts (DNS rebinding).
func New(svc genjobs.Service, token, addr string) http.Handler {
	mux := goahttp.NewMuxer()
	eh := func(ctx context.Context, w http.ResponseWriter, err error) {
		slog.ErrorContext(ctx, "request failed", "error", err)
	}
	genjobssvr.Mount(mux, genjobssvr.New(genjobs.NewEndpoints(svc), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, eh, nil))
	mcpEndpoints := mcpjobs.NewEndpoints(mcpjobs.NewMCPAdapter(genjobs.NewEndpoints(svc), &mcpjobs.MCPAdapterOptions{ErrorMapper: mcpError}))
	mcpjobssvr.Mount(mux, mcpjobssvr.New(mcpEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, eh))

	root := http.NewServeMux()
	root.Handle("/api/", mux)
	// Requests from MCP clients are marked, so that list gives them a
	// smaller page by default.
	root.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(service.WithMCP(r.Context())))
	}))
	root.HandleFunc("GET /login", loginHandler(token))
	root.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		w.Write(indexHTML)
	})
	return guard(root, token, addr)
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

// loginHandler sets the cookie from the token in the URL that `acron ui` opens,
// and redirects to the dashboard without it.
func loginHandler(token string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !equal(r.URL.Query().Get("token"), token) {
			http.Error(w, "invalid token", http.StatusUnauthorized)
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
