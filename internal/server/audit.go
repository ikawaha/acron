package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// Auditor keeps the record of the operations that change or run something.
type Auditor interface {
	AddAudit(ctx context.Context, e *store.AuditEntry) error
	Audit(ctx context.Context, target string, before int64, limit int) ([]store.AuditEntry, error)
}

// SetAudit makes the daemon record the operations that change or run
// something, on the TCP address and the socket, and serve the record
// (GET /audit).
func (s *Server) SetAudit(a Auditor) { s.audit = a }

// KindSocket is the identity of a request on the socket: the user of the
// daemon on its machine.
const KindSocket = "socket"

// statusWriter keeps the status of a response. On /mcp, it answers a call
// that WriteAccess refused with 403 instead of the error of the tool (a
// response of 200), as MCP clients take a refusal of the role: with the
// challenge for a wider scope when the identity is a token that may have it.
type statusWriter struct {
	http.ResponseWriter
	status int
	// call is what the methods of the jobs service told of the request,
	// mcp whether it came on /mcp, and challenge the WWW-Authenticate of a
	// refusal there (nil for none).
	call      *auditCall
	mcp       bool
	challenge func(r *http.Request) string
	r         *http.Request
	// refused is set once the refusal was answered in place of the
	// response of the tool.
	refused bool
}

// refuse answers a refused call of an MCP tool, once, and reports whether
// it did (the response of the tool is then left out).
func (w *statusWriter) refuse() bool {
	if !w.mcp || w.call == nil || !w.call.refused {
		return false
	}
	if !w.refused {
		w.refused = true
		w.status = http.StatusForbidden
		h := w.ResponseWriter.Header()
		h.Del("Content-Length")
		if w.challenge != nil {
			if c := w.challenge(w.r); c != "" {
				h.Set("WWW-Authenticate", c)
			}
		}
		http.Error(w.ResponseWriter, w.call.message, http.StatusForbidden)
	}
	return true
}

func (w *statusWriter) WriteHeader(code int) {
	if w.refuse() {
		return
	}
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.refuse() {
		return len(b), nil
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Flush lets a stream go on through the writer.
func (w *statusWriter) Flush() {
	if w.refused {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// socketIdentity is the identity of the requests on the socket.
var socketIdentity = Identity{Kind: KindSocket, Name: "local", Role: store.RoleWrite}

// audited records the requests of next that change or run something, with
// who sent them (the identity of the context, which it sets to the socket
// when socket), once they are answered. The methods of the jobs service
// name their operation themselves (WriteAccess); the other requests are
// named by auditAction.
func (s *Server) audited(next http.Handler, socket bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if socket {
			ctx = WithIdentity(ctx, socketIdentity)
		}
		call := &auditCall{}
		r = r.WithContext(withAuditCall(ctx, call))
		sw := &statusWriter{ResponseWriter: w, call: call, mcp: r.URL.Path == "/mcp", r: r}
		if s.oauth != nil {
			sw.challenge = func(r *http.Request) string {
				if !IdentityFrom(r.Context()).Limited {
					return ""
				}
				// The person may change over MCP, with a token that asks for it.
				return s.oauth.challenge("insufficient_scope", scopeWrite)
			}
		}
		// The other requests are named before they are served, which may
		// read their body.
		var action, target string
		var ok bool
		if s.audit != nil && !jobsPath(r.URL.Path) {
			action, target, ok = auditAction(r)
		}
		next.ServeHTTP(sw, r)
		if refusedBefore(r, call, sw.status) {
			// Not an operation, so not in the audit (whose room it would
			// take), but told, for a client that keeps sending broken
			// requests or one that tries the API.
			id := IdentityFrom(r.Context())
			slog.WarnContext(r.Context(), "a request refused before an operation", "who", id.Kind+":"+id.Name, "role", id.Role, "method", r.Method, "path", r.URL.Path, "tool", call.tool, "status", sw.status)
		}
		if s.audit == nil {
			return
		}
		if jobsPath(r.URL.Path) {
			action, target, ok = call.action, call.target, call.action != ""
		}
		if !ok {
			return
		}
		status := sw.status
		if call.status != 0 && !sw.refused {
			status = call.status
		}
		s.record(r.Context(), IdentityFrom(r.Context()), action, target, status)
	})
}

// refusedBefore reports whether r, a request to the methods of the jobs
// service that may change something, ended before it reached a method that
// changes or runs something: with status 4xx (a body that is not well
// formed, headers of MCP that do not match it, a path that no method
// serves), or as a call of an MCP tool that changes whose arguments were not
// good. The body is not read for it.
func refusedBefore(r *http.Request, call *auditCall, status int) bool {
	if call.tool != "" && call.action == "" {
		// An MCP tool that changes, whose arguments were not good: an
		// error of the tool, in a response of 200.
		return true
	}
	return jobsPath(r.URL.Path) && r.Method != http.MethodGet && r.Method != http.MethodHead &&
		call.action == "" && status >= 400 && status < 500
}

// jobsPath reports whether the methods of the jobs service serve path: the
// REST API under /api/ and the MCP tools on /mcp.
func jobsPath(path string) bool {
	return path == "/mcp" || strings.HasPrefix(path, "/api/")
}

// record adds an entry to the audit, and writes it to the log.
func (s *Server) record(ctx context.Context, id Identity, action, target string, status int) {
	if s.audit == nil {
		return
	}
	if status == 0 {
		status = http.StatusOK
	}
	e := &store.AuditEntry{At: time.Now(), Kind: id.Kind, Name: id.Name, Role: id.Role, Action: action, Target: target, Status: status}
	ctx = context.WithoutCancel(ctx)
	if err := s.audit.AddAudit(ctx, e); err != nil {
		slog.ErrorContext(ctx, "record the audit", "error", err)
	}
	slog.InfoContext(ctx, "audit", "who", id.Kind+":"+id.Name, "role", id.Role, "action", action, "target", target, "status", status)
}

// auditAction is what a request that no method of the jobs service serves
// does, if it changes or runs something, and on what (key:<name>, the
// sessions, the daemon); false for a request that changes nothing. It
// reads the body of the making of a key, and leaves it to be read again.
// The methods of the jobs service name their operation themselves
// (WriteAccess).
func auditAction(r *http.Request) (action, target string, ok bool) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return "", "", false
	}
	p := strings.Trim(r.URL.Path, "/")
	seg := strings.Split(p, "/")
	m := r.Method
	switch {
	case p == "logout":
		return "", "", false
	case p == "local/keys" && m == http.MethodPost:
		return "create_key", "key:" + peekName(r), true
	case len(seg) == 3 && seg[0] == "local" && seg[1] == "keys" && m == http.MethodDelete:
		return "delete_key", "key:" + seg[2], true
	case p == "local/oauth" && m == http.MethodDelete:
		return "revoke_mcp", oauthTarget(r), true
	case p == "local/sessions" && m == http.MethodDelete:
		return "end_sessions", "sessions", true
	case p == "local/shutdown":
		return "shutdown", "daemon", true
	case p == "local/login-code":
		return "", "", false
	case oauthPath(r.URL.Path):
		// The endpoints of the authorization server come before anyone is
		// known; a grant is recorded by the person who gave it (grant_mcp_*).
		return "", "", false
	}
	return m + " " + r.URL.Path, "", true
}

// peekBody reads the body of r (at most MaxBodyBytes) and leaves it to be
// read again.
func peekBody(r *http.Request) []byte {
	if r.Body == nil {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	r.Body = io.NopCloser(bytes.NewReader(b))
	return b
}

// peekName is the name of the JSON body of r, as a job, a group or a key
// that is made has.
func peekName(r *http.Request) string {
	var v struct {
		Name string `json:"name"`
	}
	json.Unmarshal(peekBody(r), &v)
	return v.Name
}

// handleAudit serves the record: GET /audit?target=job:<name>&before=<id>&limit=50
// (the newest first; limit at most 500).
func (s *Server) handleAudit(root *http.ServeMux) {
	root.HandleFunc("GET /audit", func(w http.ResponseWriter, r *http.Request) {
		if s.audit == nil {
			http.Error(w, "no audit", http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 {
			limit = 50
		}
		limit = min(limit, 500)
		before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
		es, err := s.audit.Audit(r.Context(), q.Get("target"), before, limit)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		type entry struct {
			ID     int64     `json:"id"`
			At     time.Time `json:"at"`
			Kind   string    `json:"kind"`
			Name   string    `json:"name"`
			Role   string    `json:"role"`
			Action string    `json:"action"`
			Target string    `json:"target"`
			Status int       `json:"status"`
		}
		out := []entry{}
		for _, e := range es {
			out = append(out, entry{e.ID, e.At, e.Kind, e.Name, e.Role, e.Action, e.Target, e.Status})
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]any{"entries": out})
	})
}

// oauthTarget is what DELETE /local/oauth takes back, for the record:
// person:<email>, client:<id> and family:<id>, those given, joined by a
// space. A family is recorded by the first 8 characters of its ID, enough to
// find it in acron oauth ls: the whole ID names the family in a refresh token
// and takes it back (UseOAuthRefreshToken), and the record is read by the
// people who only see.
func oauthTarget(r *http.Request) string {
	q := r.URL.Query()
	var out []string
	for _, k := range []struct{ param, kind string }{{"email", "person"}, {"client", "client"}, {"family", "family"}} {
		if v := strings.ToLower(strings.TrimSpace(q.Get(k.param))); v != "" {
			if k.kind == "family" && len(v) > 8 {
				v = v[:8] + "…"
			}
			out = append(out, k.kind+":"+v)
		}
	}
	return strings.Join(out, " ")
}
