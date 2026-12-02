package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ikawaha/acron/internal/store"
)

// The CLI (acron_cli) gets tokens for the REST API, which are taken there
// and not on /mcp, with the role of server.users and the scope, not capped
// by server.mcp; the page of consent is shown each time; the tokens of the
// MCP are not taken on the REST API.
func TestOAuthForTheRESTAPI(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := newFakeIdP(t)
	s, _ := newOIDCServer(t, f)
	s.SetOAuth(st, func(string) string { return "read" }) // server.mcp: read for all
	s.SetAudit(st)
	s.api.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	s.api.HandleFunc("/api/oauth-test", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	s.api.HandleFunc("POST /api/oauth-test/run", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	c := &mcpClient{t: t, h: s.Handler(), f: f, redirect: "http://localhost:61234/callback", clientID: cliClientID}
	api := map[string][]string{"resource": {"https://acron.example.internal/api"}}
	call := func(method, path, token string) int {
		return c.do(method, path, "", map[string]string{"Authorization": "Bearer " + token}).Code
	}

	// The CLI asks for the REST API only, and the clients of the MCP not.
	target, _ := c.authorizeURL(scopeWrite, "m", url.Values{"resource": {"https://acron.example.internal/mcp"}})
	alice, next := c.login("alice@example.com", target)
	if w := c.do("GET", next, "", nil, alice); w.Code != http.StatusFound || !strings.Contains(w.Header().Get("Location"), "error=invalid_target") {
		t.Errorf("the CLI for the MCP: %d %s", w.Code, w.Header().Get("Location"))
	}

	target, verifier := c.authorizeURL(scopeWrite, "a", api)
	page := c.do("GET", target, "", nil, alice)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "REST API") {
		t.Fatalf("the page of consent: %d %s", page.Code, page.Body)
	}
	tok, status := c.exchange(c.codeOf(c.consent(page, "allow", alice), "a"), verifier)
	if status != http.StatusOK || tok.Scope != scopeWrite {
		t.Fatalf("exchange: %d %+v", status, tok)
	}
	// Taken on the REST API, with write although server.mcp is read; not on /mcp.
	if code := call("GET", "/api/oauth-test", tok.Access); code != http.StatusTeapot {
		t.Errorf("GET /api/oauth-test: %d", code)
	}
	if code := c.do("POST", "/api/oauth-test/run", "", map[string]string{"Authorization": "Bearer " + tok.Access}).Code; code != http.StatusTeapot {
		t.Errorf("a change on the REST API: %d", code)
	}
	if code := c.mcp(tok.Access, listTools).Code; code != http.StatusUnauthorized {
		t.Errorf("a token of the REST API on /mcp: %d", code)
	}
	// Consented before, the page asks again: any program may give acron_cli.
	target, _ = c.authorizeURL(scopeWrite, "b", api)
	if w := c.do("GET", target, "", nil, alice); w.Code != http.StatusOK {
		t.Errorf("the CLI consented before: %d %s", w.Code, w.Header().Get("Location"))
	}
	// A refresh keeps the resource.
	next2, status := c.refresh(tok.Refresh)
	if status != http.StatusOK {
		t.Fatalf("refresh: %d", status)
	}
	if code := call("GET", "/api/oauth-test", next2.Access); code != http.StatusTeapot {
		t.Errorf("the refreshed token on the REST API: %d", code)
	}
	if code := c.mcp(next2.Access, listTools).Code; code != http.StatusUnauthorized {
		t.Errorf("the refreshed token on /mcp: %d", code)
	}
	// A token of acron:read reads only.
	target, verifier = c.authorizeURL(scopeRead, "r", api)
	ro, _ := c.exchange(c.codeOf(c.consent(c.do("GET", target, "", nil, alice), "allow", alice), "r"), verifier)
	if code := call("GET", "/api/oauth-test", ro.Access); code != http.StatusTeapot {
		t.Errorf("read: GET: %d", code)
	}
	if code := c.do("POST", "/api/oauth-test/run", "", map[string]string{"Authorization": "Bearer " + ro.Access}).Code; code != http.StatusForbidden {
		t.Errorf("read: a change: %d", code)
	}

	// A client of the MCP cannot ask for the REST API, and its tokens are
	// not taken there.
	reg := c.do("POST", "/oauth/register", `{"redirect_uris":["http://localhost/callback"],"client_name":"x"}`, nil)
	var regd struct {
		ClientID string `json:"client_id"`
	}
	json.Unmarshal(reg.Body.Bytes(), &regd)
	m := &mcpClient{t: t, h: c.h, f: f, redirect: "http://localhost:60123/callback", clientID: regd.ClientID}
	target, _ = m.authorizeURL("", "x", api)
	if w := m.do("GET", target, "", nil, alice); w.Code != http.StatusFound || !strings.Contains(w.Header().Get("Location"), "error=invalid_target") {
		t.Errorf("a client of the MCP for the REST API: %d %s", w.Code, w.Header().Get("Location"))
	}
	target, verifier = m.authorizeURL("", "y", nil)
	mt, _ := m.exchange(m.codeOf(m.consent(m.do("GET", target, "", nil, alice), "allow", alice), "y"), verifier)
	if code := call("GET", "/api/oauth-test", mt.Access); code != http.StatusUnauthorized {
		t.Errorf("a token of the MCP on the REST API: %d", code)
	}
	if code := c.mcp(mt.Access, listTools).Code; code != http.StatusTeapot {
		t.Errorf("a token of the MCP on /mcp: %d", code)
	}

	// The grants are recorded by what they are for.
	es, _ := st.Audit(context.Background(), "", 0, 50)
	var got []string
	for _, e := range es {
		if strings.HasPrefix(e.Action, "grant_") {
			got = append(got, e.Action)
		}
	}
	if strings.Join(got, " ") != "grant_mcp_read grant_api_read grant_api_write" {
		t.Errorf("records: %v", got)
	}
}
