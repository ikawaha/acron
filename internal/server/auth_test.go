package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	send := func(method, path, key, body string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Host = "127.0.0.1:7319"
		r.Header.Set("Authorization", "Bearer "+key)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if path == "/mcp" {
			setMCPHeaders(r, body)
		}
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, tt := range []struct {
		name, method, path, body string
		key                      string
		want                     int
		who                      string
	}{
		{"read key GET", "GET", "/api/jobs", "", reader, answered, "key:monitor:read"},
		{"read key run", "POST", "/api/jobs/x/run", "", reader, http.StatusForbidden, ""},
		{"read key dry run", "POST", "/api/jobs/x/dry-run", "", reader, http.StatusForbidden, ""},
		{"read key delete", "DELETE", "/api/jobs/x", "", reader, http.StatusForbidden, ""},
		{"read key preview", "POST", "/api/schedule/preview", `{"type":"daily","at":["09:00"]}`, reader, answered, "key:monitor:read"},
		{"write key run", "POST", "/api/jobs/x/run", "", writer, answered, "key:ci:write"},
		{"the token is for the socket", "POST", "/api/jobs/x/run", "", "secret", http.StatusUnauthorized, ""},
		{"unknown key", "GET", "/api/jobs", "", "acron_nope", http.StatusUnauthorized, ""},
	} {
		fakeSeen = ""
		w := send(tt.method, tt.path, tt.key, tt.body)
		if !codeIs(w.Code, tt.want) || fakeSeen != tt.who {
			t.Errorf("%s: %d %q, want %d %q (%s)", tt.name, w.Code, fakeSeen, tt.want, tt.who, w.Body)
		}
	}
	// A refusal on the REST API is an error of the design, which the
	// dashboard shows by its message.
	if w := send("POST", "/api/jobs/x/run", reader, ""); !strings.Contains(w.Body.String(), `"name":"forbidden"`) || !strings.Contains(w.Body.String(), "which only reads") {
		t.Errorf("the refusal: %s", w.Body)
	}
	mcp := func(key, body string, header ...string) *httptest.ResponseRecorder {
		return send("POST", "/mcp", key, body, header...)
	}
	const runX = `"name":"run_job","arguments":{"name":"x"},` + mcpMeta
	for _, tt := range []struct {
		name, key, body string
		want            int
		// ran is the method the fake service ran ("" for none).
		ran string
	}{
		{"read key lists the tools", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + mcpMeta + `}}`, answered, ""},
		{"read key calls a tool that reads", reader, toolCall("list_jobs", "{}"), answered, "List"},
		{"read key runs a job", reader, toolCall("run_job", `{"name":"x"}`), http.StatusForbidden, ""},
		{"read key dry runs", reader, toolCall("dry_run_job", `{"name":"x"}`), http.StatusForbidden, ""},
		{"write key runs a job", writer, toolCall("run_job", `{"name":"x"}`), answered, "Run"},
		{"read key escapes the name", reader, toolCall("run\\u005fjob", `{"name":"x"}`), http.StatusForbidden, ""},
		// Keys in other cases or given twice, which parsers read differently
		// (#98): the role is checked on the method that Goa runs, so a read
		// key never runs a job, whichever way Goa reads them.
		{"read key sends a batch", reader, `[` + toolCall("run_job", `{"name":"x"}`) + `]`, -2, ""},
		{"read key hides the method in Method", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","Method":"tools/list","params":{` + runX + `}}`, -2, ""},
		{"read key gives the method twice", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","method":"tools/list","params":{` + runX + `}}`, -2, ""},
		{"read key hides the tool in Name", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"Name":"list_jobs",` + runX + `}}`, -2, ""},
		{"read key gives the tool twice", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{` + runX + `,"name":"list_jobs"}}`, -2, ""},
		{"read key gives the tool twice, run last", reader, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_jobs",` + runX + `}}`, -2, ""},
	} {
		if tt.want == -2 {
			// Any answer, but not a run, whatever headers the sender gives.
			for _, m := range []string{"tools/call", "tools/list"} {
				for _, n := range []string{"run_job", "list_jobs"} {
					fakeMethod = ""
					w := mcp(tt.key, tt.body, "Mcp-Method", m, "Mcp-Name", n)
					if fakeMethod == "Run" {
						t.Errorf("%s (%s %s): the read key ran the job: %d (%s)", tt.name, m, n, w.Code, w.Body)
					}
				}
			}
			continue
		}
		fakeMethod = ""
		w := mcp(tt.key, tt.body)
		if !codeIs(w.Code, tt.want) || fakeMethod != tt.ran {
			t.Errorf("%s: %d %q, want %d %q (%s)", tt.name, w.Code, fakeMethod, tt.want, tt.ran, w.Body)
		}
	}
	// The TCP address has no /local, even for a key that may write.
	if w := send("DELETE", "/local/sessions", writer, ""); w.Code != http.StatusNotFound {
		t.Errorf("a write key ended the sessions: %d", w.Code)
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
		r := httptest.NewRequest("POST", "/api/jobs/x/run", nil)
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
	if w := req("acron.example.internal", map[string]string{csrfHeader: "1", "Origin": "https://acron.example.internal"}, session); !codeIs(w.Code, answered) {
		t.Errorf("the public origin: %d", w.Code)
	}
	if w := req("acron.example.internal", map[string]string{csrfHeader: "1", "Origin": "https://evil.example"}, session); w.Code != http.StatusForbidden {
		t.Errorf("another origin: %d", w.Code)
	}
}
