package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

func TestCheckCIMD(t *testing.T) {
	const id = "https://example.com/client.json"
	good := `{"client_id":"` + id + `","client_name":"Claude Code","redirect_uris":["http://localhost/callback","http://127.0.0.1/callback","https://example.com/cb"],
		"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"token_endpoint_auth_method":"none"}`
	c, err := checkCIMD(id, []byte(good))
	if err != nil || c.ID != id || c.Name != "Claude Code" || strings.Join(c.RedirectURIs, " ") != "http://localhost/callback http://127.0.0.1/callback" {
		t.Fatalf("good: %+v %v", c, err)
	}
	for name, doc := range map[string]string{
		"not JSON":             `{`,
		"another client_id":    `{"client_id":"https://example.com/other.json","client_name":"x","redirect_uris":["http://localhost/cb"]}`,
		"no name":              `{"client_id":"` + id + `","redirect_uris":["http://localhost/cb"]}`,
		"a secret":             `{"client_id":"` + id + `","client_name":"x","redirect_uris":["http://localhost/cb"],"client_secret":"s"}`,
		"a method with secret": `{"client_id":"` + id + `","client_name":"x","redirect_uris":["http://localhost/cb"],"token_endpoint_auth_method":"client_secret_basic"}`,
		"methods without none": `{"client_id":"` + id + `","client_name":"x","redirect_uris":["http://localhost/cb"],"token_endpoint_auth_methods_supported":["private_key_jwt"]}`,
		"no code grant":        `{"client_id":"` + id + `","client_name":"x","redirect_uris":["http://localhost/cb"],"grant_types":["client_credentials"]}`,
		"no code response":     `{"client_id":"` + id + `","client_name":"x","redirect_uris":["http://localhost/cb"],"response_types":["token"]}`,
		"no loopback redirect": `{"client_id":"` + id + `","client_name":"x","redirect_uris":["https://example.com/cb"]}`,
	} {
		if _, err := checkCIMD(id, []byte(doc)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestCacheAge(t *testing.T) {
	for cc, want := range map[string]time.Duration{
		"":                      cimdDefaultAge,
		"max-age=3600":          time.Hour,
		"public, max-age=600":   10 * time.Minute,
		"max-age=10":            cimdMinAge,
		"max-age=9999999":       cimdMaxAge,
		"no-store":              cimdMinAge,
		"max-age=600, no-cache": cimdMinAge,
		`max-age="1200"`:        20 * time.Minute,
		"max-age=abc":           cimdDefaultAge,
	} {
		if got := cacheAge(cc); got != want {
			t.Errorf("%q: %v, want %v", cc, got, want)
		}
	}
}

func TestSpecialUse(t *testing.T) {
	for _, v := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0",
		"::1", "fe80::1", "fc00::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::a00:1", "2001:db8::1", "224.0.0.1", "255.255.255.255"} {
		if !specialUse(netip.MustParseAddr(v)) {
			t.Errorf("%s: not of special use", v)
		}
	}
	for _, v := range []string{"8.8.8.8", "160.79.104.10", "2606:4700::1111"} {
		if specialUse(netip.MustParseAddr(v)) {
			t.Errorf("%s: of special use", v)
		}
	}
}

// cimdServer serves documents of clients over TLS on the loopback; doc
// says what /client.json answers.
type cimdServer struct {
	*httptest.Server
	hits   atomic.Int32
	status atomic.Int32
	cc     atomic.Value // Cache-Control
	body   atomic.Value
}

func newCIMDServer(t *testing.T) *cimdServer {
	c := &cimdServer{}
	c.status.Store(http.StatusOK)
	c.cc.Store("")
	c.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.hits.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Accept") != "application/json" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/moved.json":
			http.Redirect(w, r, "/client.json", http.StatusFound)
			return
		case "/large.json":
			w.Write([]byte(`{"client_id":"` + c.URL + `/large.json","client_name":"` + strings.Repeat("x", cimdMaxSize) + `"}`))
			return
		}
		if v := c.cc.Load().(string); v != "" {
			w.Header().Set("Cache-Control", v)
		}
		w.WriteHeader(int(c.status.Load()))
		w.Write([]byte(c.body.Load().(string)))
	}))
	c.body.Store(`{"client_id":"` + c.URL + `/client.json","client_name":"Claude Code","redirect_uris":["http://localhost/callback","http://127.0.0.1/callback"],"token_endpoint_auth_method":"none"}`)
	t.Cleanup(c.Close)
	return c
}

// testResolver fetches from the server of the tests, on the loopback.
func testResolver(c *cimdServer, ids ...string) *cimdResolver {
	r := newCIMDResolver(ids)
	cl := c.Client()
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cl.Timeout = cimdTimeout
	r.client = cl
	return r
}

func TestCIMDResolver(t *testing.T) {
	ctx := context.Background()
	srv := newCIMDServer(t)
	id := srv.URL + "/client.json"
	r := testResolver(srv, id, srv.URL+"/moved.json", srv.URL+"/large.json")
	now := time.Now()
	r.now = func() time.Time { return now }

	if _, err := r.resolve(ctx, srv.URL+"/other.json"); !errors.Is(err, errCIMDNotListed) {
		t.Errorf("not listed: %v", err)
	}
	if srv.hits.Load() != 0 {
		t.Error("a client not listed was fetched")
	}
	c, err := r.resolve(ctx, id)
	if err != nil || c.Name != "Claude Code" {
		t.Fatalf("resolve: %+v %v", c, err)
	}
	r.resolve(ctx, id)
	if n := srv.hits.Load(); n != 1 {
		t.Errorf("fetched %d times within its time", n)
	}
	// Past its time, a failure that may pass uses the document kept...
	now = now.Add(cimdDefaultAge + time.Minute)
	srv.status.Store(http.StatusServiceUnavailable)
	if c, err := r.resolve(ctx, id); err != nil || c.Name != "Claude Code" {
		t.Errorf("unavailable with a document kept: %+v %v", c, err)
	}
	// ...but a document not good is not kept, nor used.
	srv.status.Store(http.StatusOK)
	srv.body.Store(`{"client_id":"` + srv.URL + `/other.json","client_name":"x","redirect_uris":["http://localhost/cb"]}`)
	if _, err := r.resolve(ctx, id); err == nil || errors.Is(err, errCIMDUnavailable) {
		t.Errorf("a document not good: %v", err)
	}
	srv.status.Store(http.StatusServiceUnavailable)
	if _, err := r.resolve(ctx, id); !errors.Is(err, errCIMDUnavailable) {
		t.Errorf("unavailable after a document not good: %v", err)
	}
	if _, err := r.resolve(ctx, srv.URL+"/moved.json"); err == nil || !strings.Contains(err.Error(), "status 302") {
		t.Errorf("a redirect: %v", err)
	}
	if _, err := r.resolve(ctx, srv.URL+"/large.json"); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("a large document: %v", err)
	}

	// The client of the daemon does not connect to the loopback.
	d := newCIMDResolver([]string{id})
	if _, err := d.resolve(ctx, id); !errors.Is(err, errCIMDUnavailable) || !strings.Contains(err.Error(), "not fetched from 127.0.0.1") {
		t.Errorf("the loopback: %v", err)
	}
}

// Claude Code comes by its document: no registration, a page of consent
// each time naming the host of the document, and its tokens work.
func TestOAuthByCIMD(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	docs := newCIMDServer(t)
	id := docs.URL + "/client.json"
	f := newFakeIdP(t)
	s, _ := newOIDCServer(t, f)
	s.SetOAuth(st, func(string) string { return "write" })
	s.SetMCPClients([]string{id}, false)
	s.oauth.cimd = testResolver(docs, id)
	s.api.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	c := &mcpClient{t: t, h: s.Handler(), f: f, redirect: "http://localhost:60123/callback", clientID: id}

	var meta map[string]any
	json.Unmarshal(c.do("GET", "/.well-known/oauth-authorization-server", "", nil).Body.Bytes(), &meta)
	if meta["client_id_metadata_document_supported"] != true || meta["registration_endpoint"] != nil {
		t.Errorf("metadata: %v", meta)
	}
	if w := c.do("POST", "/oauth/register", `{"redirect_uris":["http://localhost/cb"]}`, nil); w.Code != http.StatusNotFound {
		t.Errorf("registration when it is off: %d", w.Code)
	}

	host := strings.TrimPrefix(docs.URL, "https://")
	target, verifier := c.authorizeURL("", "s1", nil)
	alice, next := c.login("alice@example.com", target)
	page := c.do("GET", next, "", nil, alice)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), host) || !strings.Contains(page.Body.String(), "Claude Code") {
		t.Fatalf("the page of consent: %d %s", page.Code, page.Body)
	}
	tok, status := c.exchange(c.codeOf(c.consent(page, "allow", alice), "s1"), verifier)
	if status != http.StatusOK {
		t.Fatalf("exchange: %d", status)
	}
	if w := c.mcp(tok.Access, listTools); w.Code != http.StatusTeapot {
		t.Errorf("the token: %d", w.Code)
	}
	if _, status := c.refresh(tok.Refresh); status != http.StatusOK {
		t.Errorf("refresh: %d", status)
	}
	// Consented before, it asks again: any program may give this client_id.
	target, _ = c.authorizeURL("", "s2", nil)
	if w := c.do("GET", target, "", nil, alice); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `name="request"`) {
		t.Errorf("a client of CIMD consented before: %d %s", w.Code, w.Header().Get("Location"))
	}

	// Not listed, or a document that cannot be had: shown, not sent back.
	c.clientID = docs.URL + "/other.json"
	target, _ = c.authorizeURL("", "s3", nil)
	if w := c.do("GET", target, "", nil, alice); w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
		t.Errorf("not listed: %d %s", w.Code, w.Header().Get("Location"))
	}
	c.clientID = id
	s.oauth.cimd = testResolver(docs, id)
	docs.status.Store(http.StatusBadGateway)
	target, _ = c.authorizeURL("", "s4", nil)
	if w := c.do("GET", target, "", nil, alice); w.Code != http.StatusServiceUnavailable || w.Header().Get("Location") != "" {
		t.Errorf("unavailable: %d %s", w.Code, w.Header().Get("Location"))
	}
}
