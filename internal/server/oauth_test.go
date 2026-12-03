package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/ikawaha/acron/internal/store"
)

// mcpClient plays an MCP client such as Claude Code against the server, and
// a person at a browser.
type mcpClient struct {
	t        *testing.T
	h        http.Handler
	f        *fakeIdP
	clientID string
	redirect string
}

func (c *mcpClient) do(method, target string, body string, header map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	r.Host = "acron.example.internal"
	for k, v := range header {
		r.Header.Set(k, v)
	}
	for _, ck := range cookies {
		r.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	return w
}

func (c *mcpClient) form(target string, v url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	return c.do("POST", target, v.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, cookies...)
}

// login logs a person in at the provider through /login/oidc?next=next, and
// returns the cookie of their session and where the browser goes after.
func (c *mcpClient) login(email, next string) (*http.Cookie, string) {
	c.t.Helper()
	w := c.do("GET", "/login/oidc?next="+url.QueryEscape(next), "", nil)
	loc, _ := url.Parse(w.Header().Get("Location"))
	q := loc.Query()
	var state *http.Cookie
	for _, ck := range w.Result().Cookies() {
		if strings.HasSuffix(ck.Name, "_oidc") {
			state = ck
		}
	}
	code := "code-" + q.Get("state")[:10]
	c.f.mu.Lock()
	c.f.codes[code] = fakeCode{challenge: q.Get("code_challenge"), claims: map[string]any{"iss": c.f.srv.URL, "aud": "acron-client", "sub": email,
		"exp": 9999999999, "iat": 1, "nonce": q.Get("nonce"), "email": email, "email_verified": true, "hd": "example.com"}}
	c.f.mu.Unlock()
	w = c.do("GET", "/login/oidc/callback?state="+q.Get("state")+"&code="+code, "", nil, state)
	m := regexp.MustCompile(`content="0;url=([^"]*)"`).FindStringSubmatch(w.Body.String())
	session := cookieOf(w, "__Host-acron_session_7319")
	if session == nil || m == nil {
		c.t.Fatalf("login of %s: %d %s", email, w.Code, w.Body)
	}
	return session, strings.ReplaceAll(m[1], "&amp;", "&")
}

// authorizeURL is an authorization request of the client, with a verifier
// of PKCE.
func (c *mcpClient) authorizeURL(scope, state string, extra url.Values) (string, string) {
	verifier := strings.Repeat("v", 20) + state + strings.Repeat("x", 30)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {c.clientID}, "redirect_uri": {c.redirect}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "scope": {scope},
		"resource": {"https://acron.example.internal/mcp"}}
	for k, v := range extra {
		q[k] = v
	}
	return "/oauth/authorize?" + q.Encode(), verifier
}

var formField = regexp.MustCompile(`name="(request|csrf)" value="([^"]*)"`)

// consent answers the page of consent, and returns where the browser goes.
func (c *mcpClient) consent(page *httptest.ResponseRecorder, decision string, session *http.Cookie) *httptest.ResponseRecorder {
	c.t.Helper()
	v := url.Values{"decision": {decision}}
	for _, m := range formField.FindAllStringSubmatch(page.Body.String(), -1) {
		v.Set(m[1], strings.NewReplacer("&amp;", "&", "&#34;", `"`, "&#39;", "'").Replace(m[2]))
	}
	if v.Get("request") == "" || v.Get("csrf") == "" {
		c.t.Fatalf("no form of consent: %d %s", page.Code, page.Body)
	}
	return c.form("/oauth/consent", v, session)
}

// codeOf reads the code from the redirect back to the client.
func (c *mcpClient) codeOf(w *httptest.ResponseRecorder, state string) string {
	c.t.Helper()
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusFound || !strings.HasPrefix(loc.String(), "http://localhost:") || loc.Query().Get("state") != state ||
		loc.Query().Get("iss") != "https://acron.example.internal" || loc.Query().Get("code") == "" {
		c.t.Fatalf("back to the client: %d %s %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	return loc.Query().Get("code")
}

type tokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Scope   string `json:"scope"`
	Error   string `json:"error"`
}

func (c *mcpClient) exchange(code, verifier string) (tokens, int) {
	w := c.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {c.redirect},
		"client_id": {c.clientID}, "code_verifier": {verifier}})
	var t tokens
	json.Unmarshal(w.Body.Bytes(), &t)
	return t, w.Code
}

func (c *mcpClient) refresh(rt string) (tokens, int) {
	w := c.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {c.clientID}})
	var t tokens
	json.Unmarshal(w.Body.Bytes(), &t)
	return t, w.Code
}

// mcp sends an MCP request with the access token.
func (c *mcpClient) mcp(access, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/mcp", nil)
	setMCPHeaders(r, body)
	header := map[string]string{"Authorization": "Bearer " + access, "Content-Type": "application/json"}
	for _, k := range []string{"Accept", "MCP-Protocol-Version", "Mcp-Method", "Mcp-Name"} {
		if v := r.Header.Get(k); v != "" {
			header[k] = v
		}
	}
	return c.do("POST", "/mcp", body, header)
}

const (
	listTools = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + mcpMeta + `}}`
	runJob    = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"run_job","arguments":{"name":"x"},` + mcpMeta + `}}`
)

func TestMCPOAuth(t *testing.T) {
	f := newFakeIdP(t)
	s, roles := newOIDCServer(t, f)
	roles.Store("bob@example.com", "write") // writes, but not over MCP
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	mcpWriters := &sync.Map{}
	mcpWriters.Store("alice@example.com", true)
	s.SetOAuth(st, func(email string) string {
		if _, ok := mcpWriters.Load(email); ok {
			return "write"
		}
		return "read"
	})
	s.SetAudit(st)
	c := &mcpClient{t: t, h: s.Handler(), f: f}

	// 1. No token: 401, and where the client finds how to log in.
	w := c.do("POST", "/mcp", listTools, nil)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Header().Get("WWW-Authenticate"),
		`resource_metadata="https://acron.example.internal/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("401: %d %q", w.Code, w.Header().Get("WWW-Authenticate"))
	}
	var meta map[string]any
	json.Unmarshal(c.do("GET", "/.well-known/oauth-protected-resource/mcp", "", nil).Body.Bytes(), &meta)
	// Only acron:read is told of: a client that asks for all it is told of
	// (as Claude Code does) gets read at first, and asks for write on a 403.
	if meta["resource"] != "https://acron.example.internal/mcp" || fmt.Sprint(meta["scopes_supported"]) != "[acron:read]" {
		t.Errorf("resource metadata: %v", meta)
	}
	json.Unmarshal(c.do("GET", "/.well-known/oauth-authorization-server", "", nil).Body.Bytes(), &meta)
	if meta["issuer"] != "https://acron.example.internal" || meta["registration_endpoint"] != "https://acron.example.internal/oauth/register" ||
		meta["authorization_response_iss_parameter_supported"] != true || fmt.Sprint(meta["scopes_supported"]) != "[acron:read]" {
		t.Errorf("server metadata: %v", meta)
	}

	// 2. Registration: loopback redirects only.
	if w := c.do("POST", "/oauth/register", `{"redirect_uris":["https://evil.example/cb"],"client_name":"x"}`, nil); w.Code != http.StatusBadRequest {
		t.Errorf("a redirect off the loopback: %d", w.Code)
	}
	if w := c.do("POST", "/oauth/register", `{"redirect_uris":["http://localhost:1/cb"],"token_endpoint_auth_method":"client_secret_basic"}`, nil); w.Code != http.StatusBadRequest {
		t.Errorf("a confidential client: %d", w.Code)
	}
	w = c.do("POST", "/oauth/register", `{"redirect_uris":["http://localhost:53682/callback"],"client_name":"Claude Code‮"}`, nil)
	var reg map[string]any
	json.Unmarshal(w.Body.Bytes(), &reg)
	if w.Code != http.StatusCreated || reg["client_id"] == nil || reg["client_name"] != "Claude Code" {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	c.clientID = reg["client_id"].(string)
	c.redirect = "http://localhost:60123/callback" // another port of the loopback

	// 3. Authorization: the person logs in with the provider first, then
	// consents; the code goes back to the loopback with the state and iss.
	target, verifier := c.authorizeURL("", "s1", nil)
	w = c.do("GET", target, "", nil)
	if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/login/oidc?next=") {
		t.Fatalf("authorize without a login: %d %s", w.Code, w.Header().Get("Location"))
	}
	alice, next := c.login("alice@example.com", target)
	if next != target {
		t.Fatalf("after the login: %q, want %q", next, target)
	}
	page := c.do("GET", next, "", map[string]string{"Accept-Language": "ja"}, alice)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "見るだけ") || !strings.Contains(page.Body.String(), "localhost:60123") ||
		strings.Contains(page.Header().Get("Content-Security-Policy"), "form-action") {
		t.Fatalf("consent page: %d %s", page.Code, page.Body)
	}
	code := c.codeOf(c.consent(page, "allow", alice), "s1")
	if _, status := c.exchange(code, "wrong"+verifier); status != http.StatusBadRequest {
		t.Errorf("a wrong verifier: %d", status)
	}
	target, verifier = c.authorizeURL("", "s2", nil)
	code = c.codeOf(c.do("GET", target, "", nil, alice), "s2") // consented before: no page
	tok, status := c.exchange(code, verifier)
	if status != http.StatusOK || !strings.HasPrefix(tok.Access, "acron_at_") || tok.Scope != "acron:read" {
		t.Fatalf("exchange: %d %+v", status, tok)
	}
	if _, status := c.exchange(code, verifier); status != http.StatusBadRequest {
		t.Errorf("a code used twice: %d", status)
	}

	// 4. The token on /mcp: reads; a change gets 403 insufficient_scope, as
	// alice may change over MCP with a token that asks for it. Not for the API.
	if w := c.mcp(tok.Access, listTools); !codeIs(w.Code, answered) {
		t.Errorf("tools/list: %d %s", w.Code, w.Body)
	}
	if w := c.mcp(tok.Access, runJob); w.Code != http.StatusForbidden || !strings.Contains(w.Header().Get("WWW-Authenticate"), `error="insufficient_scope", scope="acron:write"`) {
		t.Errorf("run_job with acron:read: %d %q", w.Code, w.Header().Get("WWW-Authenticate"))
	}
	// The same for a client that takes JSON only, without a stream.
	jsonOnly := map[string]string{"Authorization": "Bearer " + tok.Access, "Content-Type": "application/json", "Accept": "application/json",
		"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "run_job"}
	if w := c.do("POST", "/mcp", runJob, jsonOnly); w.Code != http.StatusForbidden || !strings.Contains(w.Header().Get("WWW-Authenticate"), `error="insufficient_scope"`) {
		t.Errorf("run_job with acron:read, JSON only: %d %q", w.Code, w.Header().Get("WWW-Authenticate"))
	}
	if w := c.do("GET", "/api/status", "", map[string]string{"Authorization": "Bearer " + tok.Access}); w.Code != http.StatusUnauthorized {
		t.Errorf("the token on the API: %d", w.Code)
	}

	// 5. Step up: write is asked once more on the page, then given.
	target, verifier = c.authorizeURL("acron:write", "s3", nil)
	page = c.do("GET", target, "", nil, alice)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "create, change, delete and run") {
		t.Fatalf("consent to write: %d %s", page.Code, page.Body)
	}
	tw, _ := c.exchange(c.codeOf(c.consent(page, "allow", alice), "s3"), verifier)
	if tw.Scope != "acron:write" {
		t.Fatalf("write token: %+v", tw)
	}
	if w := c.mcp(tw.Access, runJob); !codeIs(w.Code, answered) {
		t.Errorf("run_job with acron:write: %d %s", w.Code, w.Body)
	}

	// 6. Refresh: a new pair; the old refresh token used again takes back
	// the family.
	t2, status := c.refresh(tw.Refresh)
	if status != http.StatusOK || t2.Access == tw.Access || t2.Scope != "acron:write" {
		t.Fatalf("refresh: %d %+v", status, t2)
	}
	if w := c.mcp(t2.Access, runJob); !codeIs(w.Code, answered) {
		t.Errorf("refreshed token: %d", w.Code)
	}
	if _, status := c.refresh(tw.Refresh); status != http.StatusBadRequest {
		t.Errorf("a refresh token used again: %d", status)
	}
	if w := c.mcp(t2.Access, listTools); w.Code != http.StatusUnauthorized {
		t.Errorf("the family after a reuse: %d", w.Code)
	}

	// 7. Revocation takes back the family.
	target, verifier = c.authorizeURL("acron:write", "s4", nil)
	t3, _ := c.exchange(c.codeOf(c.do("GET", target, "", nil, alice), "s4"), verifier)
	c.form("/oauth/revoke", url.Values{"token": {t3.Refresh}})
	if w := c.mcp(t3.Access, listTools); w.Code != http.StatusUnauthorized {
		t.Errorf("after the revocation: %d", w.Code)
	}

	// 8. Who gets what: dave (reads) and bob (writes, not over MCP) ask for
	// write and get read; their 403 asks for nothing more.
	for _, who := range []string{"dave@example.com", "bob@example.com"} {
		target, verifier := c.authorizeURL("acron:write", "s-"+who[:3], nil)
		session, _ := c.login(who, target)
		page := c.do("GET", target, "", nil, session)
		if !strings.Contains(page.Body.String(), "over MCP you may only read") {
			t.Errorf("%s: no note of read only: %s", who, page.Body)
		}
		tk, _ := c.exchange(c.codeOf(c.consent(page, "allow", session), "s-"+who[:3]), verifier)
		w := c.mcp(tk.Access, runJob)
		if tk.Scope != "acron:read" || w.Code != http.StatusForbidden || strings.Contains(w.Header().Get("WWW-Authenticate"), "insufficient_scope") {
			t.Errorf("%s: scope %q, run_job %d %q", who, tk.Scope, w.Code, w.Header().Get("WWW-Authenticate"))
		}
	}

	// 9. A person taken out of server.users: out at the next request, and
	// no refresh.
	target, verifier = c.authorizeURL("acron:write", "s5", nil)
	t5, _ := c.exchange(c.codeOf(c.do("GET", target, "", nil, alice), "s5"), verifier)
	roles.Store("alice@example.com", "")
	if w := c.mcp(t5.Access, listTools); w.Code != http.StatusForbidden {
		t.Errorf("taken out: %d", w.Code)
	}
	if _, status := c.refresh(t5.Refresh); status != http.StatusBadRequest {
		t.Errorf("refresh of one taken out: %d", status)
	}
	roles.Store("alice@example.com", "write")

	// 10. Requests that go wrong.
	bad := []struct {
		name   string
		target string
		want   int
		errOf  string // the error sent back to the client, if it goes back
	}{
		{"unknown client", "/oauth/authorize?client_id=nope&redirect_uri=" + url.QueryEscape(c.redirect), http.StatusBadRequest, ""},
		{"another redirect", func() string {
			u, _ := c.authorizeURL("", "b1", url.Values{"redirect_uri": {"http://localhost:60123/other"}})
			return u
		}(), http.StatusBadRequest, ""},
		{"no PKCE", func() string {
			u, _ := c.authorizeURL("", "b2", url.Values{"code_challenge": {""}})
			return u
		}(), http.StatusFound, "invalid_request"},
		{"another resource", func() string {
			u, _ := c.authorizeURL("", "b3", url.Values{"resource": {"https://other.example/mcp"}})
			return u
		}(), http.StatusFound, "invalid_target"},
		{"an unknown scope", func() string {
			u, _ := c.authorizeURL("admin", "b4", nil)
			return u
		}(), http.StatusFound, "invalid_scope"},
	}
	for _, b := range bad {
		w := c.do("GET", b.target, "", nil, alice)
		loc, _ := url.Parse(w.Header().Get("Location"))
		if w.Code != b.want || (b.errOf != "" && loc.Query().Get("error") != b.errOf) {
			t.Errorf("%s: %d %s", b.name, w.Code, w.Header().Get("Location"))
		}
	}
	// The form of consent: from this browser only, and not from another site.
	// (erin has not consented to the client yet, so the page is shown.)
	target, _ = c.authorizeURL("acron:write", "b5", nil)
	erin, _ := c.login("erin@example.com", target)
	page = c.do("GET", target, "", nil, erin)
	v := url.Values{"decision": {"allow"}}
	for _, m := range formField.FindAllStringSubmatch(page.Body.String(), -1) {
		v.Set(m[1], m[2])
	}
	if w := c.form("/oauth/consent", v, alice); w.Code != http.StatusForbidden {
		t.Errorf("the form of erin sent by alice: %d", w.Code)
	}
	if w := c.do("POST", "/oauth/consent", v.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example"}, erin); w.Code != http.StatusForbidden {
		t.Errorf("from another site: %d", w.Code)
	}
	if w := c.consent(page, "deny", erin); !strings.Contains(w.Header().Get("Location"), "error=access_denied") {
		t.Errorf("deny: %s", w.Header().Get("Location"))
	}
	// A login goes on only to an authorization request of this site.
	if _, next := c.login("dave@example.com", "https://evil.example/"); next != "/" {
		t.Errorf("next off the site: %q", next)
	}

	// The record of operations: the grants by the people who gave them, the
	// changes over MCP by the person; nothing of the endpoints of OAuth.
	entries, err := st.Audit(t.Context(), "", 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Kind+":"+e.Name+" "+e.Action] = true
		if e.Kind == "" || strings.Contains(e.Action, "/oauth/") {
			t.Errorf("an entry of nobody: %+v", e)
		}
	}
	for _, want := range []string{"user:alice@example.com grant_mcp_read", "user:alice@example.com grant_mcp_write",
		"user:dave@example.com grant_mcp_read", "oauth:alice@example.com run_job", "oauth:dave@example.com run_job"} {
		if !seen[want] {
			t.Errorf("no %q in the record (%v)", want, seen)
		}
	}
}
