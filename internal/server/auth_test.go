package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	mcpjobs "github.com/ikawaha/acron/gen/mcp_jobs"
	"github.com/ikawaha/acron/internal/store"
)

func newKeyServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, _ := newTestServer()
	s.SetAPIKeys(st)
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := IdentityFrom(r.Context())
		w.Header().Set("X-Who", id.Kind+":"+id.Name+":"+id.Role)
		w.WriteHeader(http.StatusTeapot)
	})
	s.api.Handle("/api/", ok)
	s.api.Handle("/mcp", ok)
	return s, st
}

// makeKey makes an API key over the socket and gives its value.
func makeKey(t *testing.T, s *Server, name, role string) string {
	t.Helper()
	w := httptest.NewRecorder()
	s.LocalHandler().ServeHTTP(w, httptest.NewRequest("POST", "/local/keys", strings.NewReader(`{"name":"`+name+`","role":"`+role+`"}`)))
	var res struct{ Name, Role, Key string }
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &res) != nil || !strings.HasPrefix(res.Key, "acron_") {
		t.Fatalf("make key %s: %d %s", name, w.Code, w.Body)
	}
	return res.Key
}

func TestAPIKeysAndRoles(t *testing.T) {
	s, _ := newKeyServer(t)
	h := s.Handler()
	reader := makeKey(t, s, "monitor", "read")
	writer := makeKey(t, s, "ci", "write")
	bearer := func(k string) map[string]string { return map[string]string{"Authorization": "Bearer " + k} }
	mcp := func(key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
		r.Host = "127.0.0.1:7319"
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, tt := range []struct {
		name, method, path string
		key                string
		want               int
		who                string
	}{
		{"read key GET", "GET", "/api/jobs", reader, http.StatusTeapot, "key:monitor:read"},
		{"read key run", "POST", "/api/jobs/x/run", reader, http.StatusForbidden, ""},
		{"read key dry run", "POST", "/api/jobs/x/dry-run", reader, http.StatusForbidden, ""},
		{"read key delete", "DELETE", "/api/jobs/x", reader, http.StatusForbidden, ""},
		{"read key preview", "POST", "/api/schedule/preview", reader, http.StatusTeapot, "key:monitor:read"},
		{"write key run", "POST", "/api/jobs/x/run", writer, http.StatusTeapot, "key:ci:write"},
		{"the token is for the socket", "POST", "/api/jobs/x/run", "secret", http.StatusUnauthorized, ""},
		{"unknown key", "GET", "/api/jobs", "acron_nope", http.StatusUnauthorized, ""},
	} {
		w := get(h, tt.method, tt.path, nil, bearer(tt.key))
		if w.Code != tt.want || (tt.who != "" && w.Header().Get("X-Who") != tt.who) {
			t.Errorf("%s: %d %q, want %d %q (%s)", tt.name, w.Code, w.Header().Get("X-Who"), tt.want, tt.who, w.Body)
		}
	}
	for _, tt := range []struct {
		name, key, body string
		want            int
	}{
		{"read key lists the tools", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, http.StatusTeapot},
		{"read key calls a tool that reads", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_jobs","arguments":{}}}`, http.StatusTeapot},
		{"read key runs a job", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run_job","arguments":{"name":"x"}}}`, http.StatusForbidden},
		{"read key dry runs", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dry_run_job","arguments":{"name":"x"}}}`, http.StatusForbidden},
		{"read key sends a batch", reader, `[{"method":"tools/call"}]`, http.StatusBadRequest},
		{"write key runs a job", writer, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run_job","arguments":{"name":"x"}}}`, http.StatusTeapot},
		// Keys that the MCP server reads as they are written, and encoding/json
		// in any case and the last of two: refused for every role, so that a
		// tool that changes is not taken for one that reads.
		{"read key hides the method in Method", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","Method":"tools/list","params":{"name":"run_job","arguments":{"name":"x"}}}`, http.StatusBadRequest},
		{"read key gives the method twice", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","method":"tools/list","params":{"name":"run_job","arguments":{"name":"x"}}}`, http.StatusBadRequest},
		{"read key hides the tool in Name", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run_job","Name":"list_jobs","arguments":{"name":"x"}}}`, http.StatusBadRequest},
		{"read key gives the tool twice", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run_job","name":"list_jobs","arguments":{"name":"x"}}}`, http.StatusBadRequest},
		{"write key hides the method in Method", writer, `{"jsonrpc":"2.0","id":1,"method":"tools/call","Method":"tools/list","params":{"name":"run_job","arguments":{"name":"x"}}}`, http.StatusBadRequest},
		{"read key escapes the name", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run\u005fjob","arguments":{"name":"x"}}}`, http.StatusForbidden},
	} {
		if w := mcp(tt.key, tt.body); w.Code != tt.want {
			t.Errorf("%s: %d, want %d (%s)", tt.name, w.Code, tt.want, w.Body)
		}
	}
	// An MCP request with an API key is not the old registration.
	if !s.LastTCPMCP().IsZero() {
		t.Error("an API key over TCP was taken for an old registration of MCP")
	}
	mcp("secret", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if s.LastTCPMCP().IsZero() {
		t.Error("the token over TCP was not noted")
	}
}

func TestLocalKeys(t *testing.T) {
	s, _ := newKeyServer(t)
	local := s.LocalHandler()
	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		local.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	makeKey(t, s, "monitor", "read")
	for _, bad := range []string{`{"name":"monitor","role":"read"}`, `{"name":"Bad Name","role":"read"}`, `{"name":"default","role":"write"}`, `{"name":"x","role":"admin"}`, `nope`} {
		if w := do("POST", "/local/keys", bad); w.Code < 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	w := do("GET", "/local/keys", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"monitor","role":"read"`) || strings.Contains(w.Body.String(), "acron_") {
		t.Errorf("list: %d %s", w.Code, w.Body)
	}
	if w := do("DELETE", "/local/keys/monitor", ""); w.Code != http.StatusNoContent {
		t.Errorf("delete: %d", w.Code)
	}
	if w := do("DELETE", "/local/keys/monitor", ""); w.Code != http.StatusNotFound {
		t.Errorf("delete again: %d", w.Code)
	}
	// The TCP address does not serve them, even with the token.
	if w := get(s.Handler(), "GET", "/local/keys", nil, map[string]string{"Authorization": "Bearer secret"}); w.Code == http.StatusOK {
		t.Error("the TCP address lists the keys")
	}
}

func TestServerMode(t *testing.T) {
	s, m := newTestServer()
	s.SetPublic("Acron.Example.internal", "https://acron.example.internal", true)
	h := s.Handler()
	req := func(host string, header map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/status", nil)
		r.Host = host
		for k, v := range header {
			r.Header.Set(k, v)
		}
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	// The public host is taken (the token is not: 401, not 403).
	if w := req("acron.example.internal", map[string]string{"Authorization": "Bearer secret"}); w.Code != http.StatusUnauthorized {
		t.Errorf("the public host: %d", w.Code)
	}
	if w := req("evil.example", map[string]string{"Authorization": "Bearer secret"}); w.Code != http.StatusForbidden {
		t.Errorf("another host: %d", w.Code)
	}
	// A login gives a cookie for HTTPS only, and the dashboard of the public
	// origin may change things with it.
	code, err := s.codes.issue(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lr := httptest.NewRequest("GET", "/login?code="+code, nil)
	lr.Host = "acron.example.internal"
	lw := httptest.NewRecorder()
	h.ServeHTTP(lw, lr)
	var session *http.Cookie
	for _, c := range lw.Result().Cookies() {
		if c.Name == s.cookie && c.Value != "" {
			session = c
		}
	}
	if session == nil || !session.Secure || len(m.m) != 1 {
		t.Fatalf("login: %d, cookie %+v", lw.Code, session)
	}
	if w := req("acron.example.internal", map[string]string{csrfHeader: "1", "Origin": "https://acron.example.internal"}, session); w.Code != http.StatusTeapot {
		t.Errorf("the public origin: %d", w.Code)
	}
	if w := req("acron.example.internal", map[string]string{csrfHeader: "1", "Origin": "https://evil.example"}, session); w.Code != http.StatusForbidden {
		t.Errorf("another origin: %d", w.Code)
	}
}

// The tools a role that reads may call change nothing: each is a tool of
// the MCP server marked read only.
func TestReadOnlyTools(t *testing.T) {
	res, err := mcpjobs.NewMCPAdapter(genjobs.NewEndpoints(nil), nil).ToolsList(context.Background(), &mcpjobs.ToolsListPayload{})
	if err != nil {
		t.Fatal(err)
	}
	readOnly := map[string]bool{}
	for _, tool := range res.Tools {
		readOnly[tool.Name] = tool.Annotations != nil && tool.Annotations.ReadOnlyHint != nil && *tool.Annotations.ReadOnlyHint
	}
	for name := range readOnlyTools {
		if ro, ok := readOnly[name]; !ok || !ro {
			t.Errorf("%s: a tool for the role read, but not a read-only tool of the MCP server (known %v)", name, ok)
		}
	}
	for name, ro := range readOnly {
		if ro && !readOnlyTools[name] && name != "dry_run_job" {
			t.Errorf("%s: a read-only tool of the MCP server the role read may not call", name)
		}
	}
}
