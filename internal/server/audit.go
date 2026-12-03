package server

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// Auditor keeps the record of the operations that change or run something.
type Auditor interface {
	AddAudit(ctx context.Context, e *store.AuditEntry) error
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
// when socket), once they are answered. The methods name their operation
// themselves, by their interceptors (WriteAccess of the jobs service,
// LocalAccess of the local service): no request is named by its path or
// read for it here. The others that may change something and reached no
// operation are logged (refusedBefore).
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
		action, target := call.action, call.target
		if action == "" {
			return
		}
		status := sw.status
		if call.status != 0 && !sw.refused {
			status = call.status
		}
		s.record(r.Context(), IdentityFrom(r.Context()), action, target, status)
	})
}

// refusedBefore reports whether r, a request that may change something,
// ended before it reached an operation that the audit records: with status
// 4xx (a body that is not well formed, headers of MCP that do not match it,
// a path that no method serves), or as a call of an MCP tool that changes
// whose arguments were not good. The logout and the endpoints of OAuth,
// which are no operations, are left out. The body is not read for it.
func refusedBefore(r *http.Request, call *auditCall, status int) bool {
	if call.tool != "" && call.action == "" {
		// An MCP tool that changes, whose arguments were not good: an
		// error of the tool, in a response of 200.
		return true
	}
	return r.Method != http.MethodGet && r.Method != http.MethodHead && r.URL.Path != "/logout" && !oauthPath(r.URL.Path) &&
		call.action == "" && status >= 400 && status < 500
}

// jobsPath reports whether the methods of the Goa services serve path: the
// REST API under /api/, the MCP tools on /mcp, and /whoami and /audit of
// the daemon service.
func jobsPath(path string) bool {
	return path == "/mcp" || path == "/whoami" || path == "/audit" || strings.HasPrefix(path, "/api/")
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
