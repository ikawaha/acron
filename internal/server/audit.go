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

// statusWriter keeps the status of a response.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Flush lets a stream go on through the writer.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// audited records the requests of next that change or run something, with
// who sent them (the identity of the context, or the socket when socket),
// once they are answered.
func (s *Server) audited(next http.Handler, socket bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.audit == nil {
			next.ServeHTTP(w, r)
			return
		}
		action, target, ok := auditAction(r)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		id := IdentityFrom(r.Context())
		if socket {
			id = Identity{Kind: KindSocket, Name: "local", Role: store.RoleWrite}
		}
		s.record(r.Context(), id, action, target, sw.status)
	})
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

// auditAction is what a request that changes or runs something does and on
// what (job:<name>, group:<name>, key:<name>, jobs for many), in the words
// of the MCP tools; false for a request that changes nothing. It reads the
// body of an MCP request and of the making of a key, and leaves it to be
// read again.
func auditAction(r *http.Request) (action, target string, ok bool) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return "", "", false
	}
	p := strings.Trim(r.URL.Path, "/")
	seg := strings.Split(p, "/")
	m := r.Method
	switch {
	case p == "mcp":
		// Read as the role check reads it (readMCP); an ambiguous request is
		// refused on TCP, and recorded as one that may change.
		msg := readMCP(peekBody(r))
		if msg.ambiguous {
			return "mcp", "unknown", true
		}
		if msg.method != "tools/call" || readOnlyTools[msg.tool] {
			return "", "", false
		}
		target := "jobs"
		if n := msg.target; n != "" {
			target = "job:" + n
			if strings.HasSuffix(msg.tool, "_group") {
				target = "group:" + n
			}
		}
		return msg.tool, target, true
	case p == "api/schedule/preview" || p == "logout":
		return "", "", false
	case p == "api/jobs" && m == http.MethodPost:
		return "create_job", "job:" + peekName(r), true
	case p == "api/jobs/pause" || p == "api/jobs/resume":
		return seg[2] + "_jobs", "jobs", true
	case len(seg) == 3 && seg[0] == "api" && seg[1] == "jobs":
		return map[string]string{http.MethodPatch: "update_job", http.MethodDelete: "delete_job"}[m], "job:" + seg[2], m == http.MethodPatch || m == http.MethodDelete
	case len(seg) == 4 && seg[0] == "api" && seg[1] == "jobs":
		op := map[string]string{"run": "run_job", "pause": "pause_job", "resume": "resume_job", "cancel": "cancel_job", "dry-run": "dry_run_job"}[seg[3]]
		if op == "" {
			op = m + " " + r.URL.Path
		}
		return op, "job:" + seg[2], true
	case len(seg) == 5 && seg[0] == "api" && seg[1] == "jobs" && seg[3] == "items" && seg[4] == "reset":
		return "reset_items", "job:" + seg[2], true
	case len(seg) == 6 && seg[0] == "api" && seg[1] == "jobs" && seg[3] == "runs" && seg[5] == "rerun":
		return "rerun_job", "job:" + seg[2], true
	case p == "api/groups" && m == http.MethodPost:
		return "create_group", "group:" + peekName(r), true
	case len(seg) == 3 && seg[0] == "api" && seg[1] == "groups":
		return map[string]string{http.MethodPatch: "update_group", http.MethodDelete: "delete_group"}[m], "group:" + seg[2], m == http.MethodPatch || m == http.MethodDelete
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
