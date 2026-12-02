package server

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeIdP is an OpenID Connect provider for the tests: discovery, its keys,
// and a token endpoint that checks the code and PKCE and gives an ID token
// with the claims the test set for the code.
type fakeIdP struct {
	srv *httptest.Server
	key *rsa.PrivateKey

	mu     sync.Mutex
	codes  map[string]fakeCode // by code
	tokens int                 // ID tokens given
}

type fakeCode struct {
	challenge string
	claims    map[string]any
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIdP{key: key, codes: map[string]fakeCode{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/auth", "token_endpoint": f.srv.URL + "/token",
			"jwks_uri": f.srv.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, r *http.Request) {
		enc := base64.RawURLEncoding.EncodeToString
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": enc(key.N.Bytes()), "e": enc(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		c, ok := f.codes[r.Form.Get("code")]
		delete(f.codes, r.Form.Get("code"))
		f.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != c.challenge {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		f.mu.Lock()
		f.tokens++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "id_token": f.sign(t, c.claims)})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// sign is an ID token of claims, signed with RS256.
func (f *fakeIdP) sign(t *testing.T, claims map[string]any) string {
	enc := base64.RawURLEncoding.EncodeToString
	hb, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	cb, _ := json.Marshal(claims)
	signing := enc(hb) + "." + enc(cb)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Error(err)
	}
	return signing + "." + enc(sig)
}

// newOIDCServer is a server in server mode that logs the people in with f,
// for the domain example.com: alice writes, *@example.com reads.
// The roles may change after: a role "" takes a person out.
func newOIDCServer(t *testing.T, f *fakeIdP) (*Server, *sync.Map) {
	s, _ := newTestServer()
	s.SetPublic("acron.example.internal", "https://acron.example.internal", true)
	roles := &sync.Map{}
	roles.Store("alice@example.com", "write")
	s.SetRoles(func(email string) string {
		if r, ok := roles.Load(email); ok {
			return r.(string)
		}
		if strings.HasSuffix(email, "@example.com") {
			return "read"
		}
		return ""
	})
	s.SetOIDC(f.srv.URL, "acron-client", "secret", "example.com", "https://acron.example.internal")
	return s, roles
}

// oidcGet sends a request to the public host of the server, with cookies.
func oidcGet(h http.Handler, target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	r.Host = "acron.example.internal"
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// beginLogin starts a login and returns what the provider was asked, and
// the cookie of the state.
func beginLogin(t *testing.T, h http.Handler) (url.Values, *http.Cookie) {
	t.Helper()
	w := oidcGet(h, "/login/oidc")
	if w.Code != http.StatusFound {
		t.Fatalf("begin: %d %s", w.Code, w.Body)
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	var state *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "__Secure-acron_session_7319_oidc" {
			state = c
		}
	}
	if state == nil {
		t.Fatal("no cookie of the state")
	}
	return loc.Query(), state
}

func TestOIDCLogin(t *testing.T) {
	f := newFakeIdP(t)
	s, roles := newOIDCServer(t, f)
	h := s.Handler()

	// The provider is asked with PKCE, a nonce, the domain and the callback
	// under server.url; the state is bound to the browser with SameSite=Lax.
	q, state := beginLogin(t, h)
	for k, want := range map[string]string{
		"client_id": "acron-client", "redirect_uri": "https://acron.example.internal/login/oidc/callback",
		"response_type": "code", "code_challenge_method": "S256", "hd": "example.com", "scope": "openid email",
	} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	if l, ok := s.oidc.open(state.Value); q.Get("state") == "" || q.Get("nonce") == "" || q.Get("code_challenge") == "" ||
		!ok || l.state != q.Get("state") || l.nonce != q.Get("nonce") {
		t.Errorf("state %q, nonce %q, challenge %q; cookie %+v", q.Get("state"), q.Get("nonce"), q.Get("code_challenge"), l)
	}
	if state.SameSite != http.SameSiteLaxMode || !state.HttpOnly || !state.Secure || state.Path != "/login/oidc/callback" {
		t.Errorf("the cookie of the state: %+v", state)
	}

	// The provider sends the browser back with a code.
	claims := func(q url.Values, email string, verified bool, hd string) map[string]any {
		return map[string]any{"iss": f.srv.URL, "aud": "acron-client", "sub": "1", "exp": time.Now().Add(time.Hour).Unix(),
			"iat": time.Now().Unix(), "nonce": q.Get("nonce"), "email": email, "email_verified": verified, "hd": hd}
	}
	code := func(q url.Values, c map[string]any) string {
		f.mu.Lock()
		defer f.mu.Unlock()
		k := "code-" + q.Get("state")[:8]
		f.codes[k] = fakeCode{challenge: q.Get("code_challenge"), claims: c}
		return k
	}
	w := oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&code="+code(q, claims(q, "Alice@Example.com", true, "example.com")), state)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `http-equiv="refresh" content="0;url=/"`) {
		t.Fatalf("callback: %d %s", w.Code, w.Body)
	}
	session := cookieOf(w, s.cookie)
	if session == nil || session.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie %+v", session)
	}
	w = oidcGet(h, "/whoami", session)
	if strings.TrimSpace(w.Body.String()) != `{"kind":"user","name":"alice@example.com","role":"write","session":true}` {
		t.Errorf("whoami: %d %s", w.Code, w.Body)
	}
	// The callback clears the cookie of the login; sent again anyway, the
	// code it was for is spent at the provider.
	if w := oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&code=x", state); w.Code != http.StatusUnauthorized || cookieOf(w, s.cookie) != nil {
		t.Errorf("the login again: %d", w.Code)
	}

	// A reader of the domain sees, and may not run.
	q, state = beginLogin(t, h)
	w = oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&code="+code(q, claims(q, "dave@example.com", true, "example.com")), state)
	reader := cookieOf(w, s.cookie)
	if reader == nil {
		t.Fatalf("reader: %d %s", w.Code, w.Body)
	}
	r := httptest.NewRequest("POST", "/api/jobs/x/run", nil)
	r.Host = "acron.example.internal"
	r.Header.Set(csrfHeader, "1")
	r.AddCookie(reader)
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, r)
	if rw.Code != http.StatusForbidden {
		t.Errorf("a reader runs: %d", rw.Code)
	}

	for _, tt := range []struct {
		name string
		// how the login goes wrong: the claims, or the request back
		claims   func(q url.Values) map[string]any
		callback func(q url.Values, code string, state *http.Cookie) *httptest.ResponseRecorder
		want     int
	}{
		{"not of the domain", func(q url.Values) map[string]any { return claims(q, "eve@other.example", true, "other.example") }, nil, http.StatusForbidden},
		{"no domain", func(q url.Values) map[string]any { return claims(q, "eve@gmail.com", true, "") }, nil, http.StatusForbidden},
		{"not verified", func(q url.Values) map[string]any { return claims(q, "bob@example.com", false, "example.com") }, nil, http.StatusUnauthorized},
		{"not in the users", func(q url.Values) map[string]any { return claims(q, "carol@example.org", true, "example.com") }, nil, http.StatusForbidden},
		// strings.ToLower would fold the sign of Kelvin into k: kate@example.com.
		{"not ASCII", func(q url.Values) map[string]any { return claims(q, "\u212Aate@example.com", true, "example.com") }, nil, http.StatusForbidden},
		{"another nonce", func(q url.Values) map[string]any {
			c := claims(q, "alice@example.com", true, "example.com")
			c["nonce"] = "other"
			return c
		}, nil, http.StatusUnauthorized},
		{"another audience", func(q url.Values) map[string]any {
			c := claims(q, "alice@example.com", true, "example.com")
			c["aud"] = "another-client"
			return c
		}, nil, http.StatusUnauthorized},
		{"expired", func(q url.Values) map[string]any {
			c := claims(q, "alice@example.com", true, "example.com")
			c["exp"] = time.Now().Add(-time.Minute).Unix()
			return c
		}, nil, http.StatusUnauthorized},
		{"no cookie of the state", nil, func(q url.Values, code string, _ *http.Cookie) *httptest.ResponseRecorder {
			return oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&code="+code)
		}, http.StatusBadRequest},
		{"the state of another browser", nil, func(q url.Values, code string, _ *http.Cookie) *httptest.ResponseRecorder {
			return oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&code="+code, &http.Cookie{Name: "__Secure-acron_session_7319_oidc", Value: "other"})
		}, http.StatusBadRequest},
		{"a cookie changed", nil, func(q url.Values, code string, state *http.Cookie) *httptest.ResponseRecorder {
			body, _, _ := strings.Cut(state.Value, ".")
			return oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&code="+code, &http.Cookie{Name: state.Name, Value: body + ".AAAA"})
		}, http.StatusBadRequest},
		{"a cookie past its time", nil, func(q url.Values, code string, state *http.Cookie) *httptest.ResponseRecorder {
			s.oidc.now = func() time.Time { return time.Now().Add(oidcLoginTTL + time.Second) }
			defer func() { s.oidc.now = time.Now }()
			return oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&code="+code, state)
		}, http.StatusBadRequest},
		{"PKCE of another login", nil, func(q url.Values, code string, state *http.Cookie) *httptest.ResponseRecorder {
			f.mu.Lock()
			c := f.codes[code]
			c.challenge = "other"
			f.codes[code] = c
			f.mu.Unlock()
			return oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&code="+code, state)
		}, http.StatusUnauthorized},
		{"refused at the provider", nil, func(q url.Values, _ string, state *http.Cookie) *httptest.ResponseRecorder {
			return oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&error=access_denied", state)
		}, http.StatusUnauthorized},
	} {
		q, state := beginLogin(t, h)
		c := claims(q, "alice@example.com", true, "example.com")
		if tt.claims != nil {
			c = tt.claims(q)
		}
		k := code(q, c)
		var w *httptest.ResponseRecorder
		if tt.callback != nil {
			w = tt.callback(q, k, state)
		} else {
			w = oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&code="+k, state)
		}
		if w.Code != tt.want || cookieOf(w, s.cookie) != nil {
			t.Errorf("%s: %d (%s), want %d and no session", tt.name, w.Code, strings.TrimSpace(w.Body.String()), tt.want)
		}
	}

	// Taken out of server.users, a person is out at the next request, with
	// the session of before.
	if w := oidcGet(h, "/api/status", session); w.Code != http.StatusTeapot {
		t.Errorf("in: %d", w.Code)
	}
	roles.Store("alice@example.com", "")
	if w := oidcGet(h, "/api/status", session); w.Code != http.StatusForbidden {
		t.Errorf("taken out: %d", w.Code)
	}
	// The page before the login names the provider.
	if w := oidcGet(h, "/instance"); !strings.Contains(w.Body.String(), `"oidc":"127.0.0.1:`) {
		t.Errorf("instance: %s", w.Body)
	}
}

// Without server.oidc there is no login with a provider.
func TestOIDCOff(t *testing.T) {
	s, _ := newTestServer()
	if w := get(s.Handler(), "GET", "/login/oidc", nil, nil); w.Code != http.StatusNotFound {
		t.Errorf("begin: %d", w.Code)
	}
}

// With any account (no hosted_domain), a person of server.users logs in
// with an account outside of Workspace (no hd); one not in it does not.
func TestOIDCAnyAccount(t *testing.T) {
	f := newFakeIdP(t)
	s, roles := newOIDCServer(t, f)
	s.SetOIDC(f.srv.URL, "acron-client", "secret", "", "https://acron.example.internal")
	roles.Store("carol@gmail.com", "write")
	h := s.Handler()
	login := func(email string) *httptest.ResponseRecorder {
		t.Helper()
		q, state := beginLogin(t, h)
		if q.Has("hd") {
			t.Errorf("hd asked without a domain: %q", q.Get("hd"))
		}
		code := "code-" + q.Get("state")[:8]
		f.mu.Lock()
		f.codes[code] = fakeCode{challenge: q.Get("code_challenge"), claims: map[string]any{"iss": f.srv.URL, "aud": "acron-client", "sub": email,
			"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": q.Get("nonce"), "email": email, "email_verified": true}}
		f.mu.Unlock()
		return oidcGet(h, "/login/oidc/callback?state="+q.Get("state")+"&code="+code, state)
	}
	w := login("carol@gmail.com")
	if w.Code != http.StatusOK || cookieOf(w, s.cookie) == nil {
		t.Errorf("carol: %d %s", w.Code, w.Body)
	}
	if w := login("mallory@gmail.com"); w.Code != http.StatusForbidden || cookieOf(w, s.cookie) != nil {
		t.Errorf("one not in server.users: %d", w.Code)
	}
}
