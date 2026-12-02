package server

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// A consent to write gives codes with no page for writeConsentTTL after the
// person said yes; then the page asks again, and saying yes again renews
// it. A consent to read is kept.
func TestOAuthWriteConsentAskedAgain(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, c, _ := newOAuthClientOf(t, st) // alice consented to read
	now := time.Now()
	s.oauth.now = func() time.Time { return now }
	target, _ := c.authorizeURL(scopeWrite, "w0", nil)
	alice, next := c.login("alice@example.com", target)
	c.codeOf(c.consent(c.do("GET", next, "", nil, alice), "allow", alice), "w0")

	page := func(scope, state string) bool { // whether the page asks
		t.Helper()
		target, _ := c.authorizeURL(scope, state, nil)
		w := c.do("GET", target, "", nil, alice)
		switch w.Code {
		case http.StatusOK:
			return true
		case http.StatusFound:
			return false
		}
		t.Fatalf("authorize %s: %d %s", scope, w.Code, w.Body)
		return false
	}
	now = now.Add(writeConsentTTL - time.Minute)
	if page(scopeWrite, "w1") {
		t.Error("write within its time: asked again")
	}
	now = now.Add(2 * time.Minute)
	if !page(scopeWrite, "w2") {
		t.Error("write past its time: not asked again")
	}
	if page(scopeRead, "r1") {
		t.Error("read: asked again")
	}
	// Saying yes again renews the consent to write.
	target, _ = c.authorizeURL(scopeWrite, "w3", nil)
	c.codeOf(c.consent(c.do("GET", target, "", nil, alice), "allow", alice), "w3")
	now = now.Add(time.Hour)
	if page(scopeWrite, "w4") {
		t.Error("write after saying yes again: asked again")
	}
}

// The sealed request of a page of consent is of the login it was shown to:
// another login of the same person cannot post it with its own form token.
func TestOAuthConsentOfItsLoginOnly(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	_, c, _ := newOAuthClientOf(t, st) // alice consented to read
	target, _ := c.authorizeURL(scopeWrite, "a", nil)
	one, next := c.login("alice@example.com", target)
	pageOne := c.do("GET", next, "", nil, one)
	two, next := c.login("alice@example.com", target)
	pageTwo := c.do("GET", next, "", nil, two)
	field := func(page, name string) string {
		for _, m := range formField.FindAllStringSubmatch(page, -1) {
			if m[1] == name {
				return strings.NewReplacer("&amp;", "&", "&#34;", `"`, "&#39;", "'").Replace(m[2])
			}
		}
		t.Fatalf("no %s in the page", name)
		return ""
	}
	// The request of the first login, with the form token of the second.
	w := c.form("/oauth/consent", url.Values{"decision": {"allow"}, "request": {field(pageOne.Body.String(), "request")},
		"csrf": {field(pageTwo.Body.String(), "csrf")}}, two)
	if w.Code != http.StatusForbidden {
		t.Errorf("the request of another login: %d %s", w.Code, w.Header().Get("Location"))
	}
	// Each with its own goes.
	c.codeOf(c.consent(pageTwo, "allow", two), "a")
}

// Over HTTPS the cookie of the session is __Host- (Secure, Path=/, no
// Domain), and the one of the login with the provider __Secure-.
func TestCookiePrefixes(t *testing.T) {
	f := newFakeIdP(t)
	s, _ := newOIDCServer(t, f) // https
	c := &mcpClient{t: t, h: s.Handler(), f: f}
	w := c.do("GET", "/login/oidc?next="+url.QueryEscape("/oauth/authorize?x=1"), "", nil)
	var state *http.Cookie
	for _, ck := range w.Result().Cookies() {
		state = ck
	}
	if state == nil || state.Name != "__Secure-acron_session_7319_oidc" || !state.Secure {
		t.Errorf("the cookie of the login: %+v", state)
	}
	session, _ := c.login("alice@example.com", "/oauth/authorize?x=1")
	if session.Name != "__Host-acron_session_7319" || !session.Secure || session.Path != "/" || session.Domain != "" {
		t.Errorf("the cookie of the session: %+v", session)
	}

	// Over HTTP (no server mode, or an http server.url): no prefix.
	plain, _ := newTestServer()
	plain.SetPublic("acron.example.internal", "http://acron.example.internal", false)
	if plain.cookie != "acron_session_7319" || plain.stateCookie() != "acron_session_7319_oidc" {
		t.Errorf("over HTTP: %s %s", plain.cookie, plain.stateCookie())
	}
}
