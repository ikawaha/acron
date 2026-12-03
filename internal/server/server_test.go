package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGuard(t *testing.T) {
	const token = "secret"
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	session := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		c, err := r.Cookie(cookieName)
		return "", err == nil && c.Value == "session"
	}
	h := guard(ok, guardConfig{token: token, addr: "127.0.0.1:7319", session: session})

	tests := []struct {
		name   string
		method string
		path   string
		host   string
		header map[string]string
		cookie string
		want   int
	}{
		{"the token over TCP", "GET", "/api/jobs", "127.0.0.1:7319", map[string]string{"Authorization": "Bearer secret"}, "", http.StatusUnauthorized},
		{"localhost host", "GET", "/api/jobs", "localhost:7319", nil, "session", http.StatusTeapot},
		{"wrong bearer", "GET", "/api/jobs", "127.0.0.1:7319", map[string]string{"Authorization": "Bearer nope"}, "", http.StatusUnauthorized},
		{"no token", "POST", "/mcp", "127.0.0.1:7319", nil, "", http.StatusUnauthorized},
		{"other host (DNS rebinding)", "GET", "/api/jobs", "evil.example:7319", map[string]string{"Authorization": "Bearer secret"}, "", http.StatusForbidden},
		{"other port", "GET", "/api/jobs", "127.0.0.1:80", map[string]string{"Authorization": "Bearer secret"}, "", http.StatusForbidden},
		{"cookie GET", "GET", "/api/jobs", "127.0.0.1:7319", nil, "session", http.StatusTeapot},
		{"cookie POST without header", "POST", "/api/jobs/x/run", "127.0.0.1:7319", nil, "session", http.StatusForbidden},
		{"cookie POST with header", "POST", "/api/jobs/x/run", "127.0.0.1:7319", map[string]string{csrfHeader: "1"}, "session", http.StatusTeapot},
		{"cookie POST from the dashboard", "POST", "/api/jobs/x/run", "127.0.0.1:7319", map[string]string{csrfHeader: "1", "Origin": "http://127.0.0.1:7319"}, "session", http.StatusTeapot},
		{"cookie POST from another origin", "POST", "/api/jobs/x/run", "127.0.0.1:7319", map[string]string{csrfHeader: "1", "Origin": "http://evil.example"}, "session", http.StatusForbidden},
		{"cookie POST from another port", "POST", "/api/jobs/x/run", "127.0.0.1:7319", map[string]string{csrfHeader: "1", "Origin": "http://127.0.0.1:8080"}, "session", http.StatusForbidden},
		{"wrong cookie", "GET", "/api/jobs", "127.0.0.1:7319", nil, "nope", http.StatusUnauthorized},
		{"the token is not a session", "GET", "/api/jobs", "127.0.0.1:7319", nil, token, http.StatusUnauthorized},
		{"dashboard page without token", "GET", "/", "127.0.0.1:7319", nil, "", http.StatusTeapot},
		{"script of the dashboard without token", "GET", "/app.js", "127.0.0.1:7319", nil, "", http.StatusTeapot},
		{"icon of the dashboard without token", "GET", "/icon.svg", "127.0.0.1:7319", nil, "", http.StatusTeapot},
		{"logo of the dashboard without token", "GET", "/logo.svg", "127.0.0.1:7319", nil, "", http.StatusTeapot},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			r.Host = tt.host
			for k, v := range tt.header {
				r.Header.Set(k, v)
			}
			if tt.cookie != "" {
				r.AddCookie(&http.Cookie{Name: cookieName, Value: tt.cookie})
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tt.want {
				t.Errorf("status = %d, want %d", w.Code, tt.want)
			}
			for k, v := range map[string]string{"X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer", "X-Content-Type-Options": "nosniff"} {
				if got := w.Header().Get(k); got != v {
					t.Errorf("%s = %q", k, got)
				}
			}
		})
	}
}

// memSessions keeps sessions in memory, as the store does in the database.
type memSessions struct {
	mu    sync.Mutex
	m     map[string]time.Time
	email map[string]string
}

func newMemSessions() *memSessions {
	return &memSessions{m: map[string]time.Time{}, email: map[string]string{}}
}

func (m *memSessions) CreateSession(_ context.Context, hash, email string, now, exp time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.m[hash] = exp
	m.email[hash] = email
	return nil
}

func (m *memSessions) Session(_ context.Context, hash string, now time.Time) (time.Time, string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	exp, ok := m.m[hash]
	return exp, m.email[hash], ok && now.Before(exp), nil
}

func (m *memSessions) ExtendSession(_ context.Context, hash string, exp time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.m[hash]; ok {
		m.m[hash] = exp
	}
	return nil
}

func (m *memSessions) DeleteSession(_ context.Context, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.m, hash)
	return nil
}

func (m *memSessions) DeleteSessions(_ context.Context, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.m)
	clear(m.m)
	return n, nil
}

func newTestServer() (*Server, *memSessions) {
	m := newMemSessions()
	s := &Server{api: http.NewServeMux(), token: "secret", addr: "127.0.0.1:7319", codes: newLoginCodes(), sessions: m, cookie: sessionCookie("127.0.0.1:7319")}
	s.api.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	return s, m
}

// get sends a request to the TCP handler, with the cookies.
func get(h http.Handler, method, path string, cookies []*http.Cookie, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Host = "127.0.0.1:7319"
	for _, c := range cookies {
		r.AddCookie(c)
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func cookieOf(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestLogin(t *testing.T) {
	s, m := newTestServer()
	h := s.Handler()
	// The token is for the socket: the TCP address does not log in with it.
	if w := get(h, "GET", "/login?token=secret", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("the token: status = %d", w.Code)
	}
	code, err := s.codes.issue(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w := get(h, "GET", "/login?code="+code, nil, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Errorf("status = %d, location = %q", w.Code, w.Header().Get("Location"))
	}
	c := cookieOf(w, s.cookie)
	if c == nil || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.MaxAge != int(sessionTTL/time.Second) {
		t.Fatalf("cookie = %+v", c)
	}
	if c.Value == code || len(m.m) != 1 {
		t.Errorf("the cookie holds %q; %d sessions", c.Value, len(m.m))
	}
	if _, ok := m.m[c.Value]; ok {
		t.Error("the store keeps the value, not its hash")
	}
	if old := cookieOf(w, oldCookieName); old == nil || old.MaxAge >= 0 {
		t.Errorf("the old cookie is not cleared: %+v", old)
	}
	if w := get(h, "GET", "/api/status", []*http.Cookie{c}, nil); w.Code != http.StatusTeapot {
		t.Errorf("with the session: %d", w.Code)
	}
}

func TestLoginCode(t *testing.T) {
	s, _ := newTestServer()
	h := s.Handler()
	now := time.Now()
	code, err := s.codes.issue(now)
	if err != nil {
		t.Fatal(err)
	}
	if w := get(h, "GET", "/login?code="+code, nil, nil); w.Code != http.StatusSeeOther || cookieOf(w, s.cookie) == nil {
		t.Fatalf("status = %d", w.Code)
	}
	if w := get(h, "GET", "/login?code="+code, nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("second use: status = %d", w.Code)
	}
	if w := get(h, "GET", "/login?code=nope", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("unknown code: status = %d", w.Code)
	}
	if w := get(h, "GET", "/login", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("nothing: status = %d", w.Code)
	}
	old, _ := s.codes.issue(now.Add(-2 * loginCodeTTL))
	if w := get(h, "GET", "/login?code="+old, nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("expired code: status = %d", w.Code)
	}
}

// A session ends at a logout, after sessionTTL unused, and with all of them
// from the socket; each use moves its end later.
func TestSessionLifetime(t *testing.T) {
	s, m := newTestServer()
	h := s.Handler()
	login := func() *http.Cookie {
		t.Helper()
		code, err := s.codes.issue(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		c := cookieOf(get(h, "GET", "/login?code="+code, nil, nil), s.cookie)
		if c == nil {
			t.Fatal("no cookie")
		}
		return c
	}
	a, b := login(), login()
	csrf := map[string]string{csrfHeader: "1"}

	// A use moves the end later, once it is more than sessionRenew behind.
	hash := sessionHash(a.Value)
	m.m[hash] = time.Now().Add(sessionTTL - 2*sessionRenew)
	w := get(h, "GET", "/api/status", []*http.Cookie{a}, nil)
	if w.Code != http.StatusTeapot || time.Until(m.m[hash]) < sessionTTL-time.Minute {
		t.Errorf("not extended: %d, ends in %s", w.Code, time.Until(m.m[hash]))
	}
	if c := cookieOf(w, s.cookie); c == nil || c.MaxAge != int(sessionTTL/time.Second) {
		t.Errorf("cookie not renewed: %+v", c)
	}
	if w := get(h, "GET", "/api/status", []*http.Cookie{a}, nil); cookieOf(w, s.cookie) != nil {
		t.Error("renewed again within sessionRenew")
	}

	// Expired.
	m.m[sessionHash(b.Value)] = time.Now().Add(-time.Second)
	if w := get(h, "GET", "/api/status", []*http.Cookie{b}, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("expired: %d", w.Code)
	}

	// Logout ends this session only.
	c := login()
	if w := get(h, "POST", "/logout", []*http.Cookie{a}, nil); w.Code != http.StatusForbidden {
		t.Errorf("logout without the header: %d", w.Code)
	}
	w = get(h, "POST", "/logout", []*http.Cookie{a}, csrf)
	if w.Code != http.StatusNoContent {
		t.Errorf("logout: %d", w.Code)
	}
	if cl := cookieOf(w, s.cookie); cl == nil || cl.MaxAge >= 0 {
		t.Errorf("cookie not cleared: %+v", cl)
	}
	if w := get(h, "GET", "/api/status", []*http.Cookie{a}, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("after logout: %d", w.Code)
	}
	if w := get(h, "GET", "/api/status", []*http.Cookie{c}, nil); w.Code != http.StatusTeapot {
		t.Errorf("another session after the logout: %d", w.Code)
	}

	// The socket ends them all.
	w = httptest.NewRecorder()
	s.LocalHandler().ServeHTTP(w, httptest.NewRequest("DELETE", "/local/sessions", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":`) {
		t.Errorf("delete all: %d %s", w.Code, w.Body)
	}
	if w := get(h, "GET", "/api/status", []*http.Cookie{c}, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("after deleting all: %d", w.Code)
	}
	// Not on the TCP address: neither with a session, nor with the token,
	// which is for the socket where there is one.
	d := login()
	if w := get(h, "DELETE", "/local/sessions", []*http.Cookie{d}, csrf); w.Code != http.StatusForbidden {
		t.Errorf("a session deleted the sessions: %d", w.Code)
	}
	if w := get(h, "DELETE", "/local/sessions", nil, map[string]string{"Authorization": "Bearer secret"}); w.Code != http.StatusUnauthorized {
		t.Errorf("with the token: %d", w.Code)
	}
	if w := get(h, "GET", "/api/status", []*http.Cookie{d}, nil); w.Code != http.StatusTeapot {
		t.Errorf("the session after the refused deletion: %d", w.Code)
	}
}

// The page takes scripts from /app.js only.
func TestDashboardPage(t *testing.T) {
	s, _ := newTestServer()
	w := get(s.Handler(), "GET", "/", nil, nil)
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self';") || strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Errorf("CSP %q", csp)
	}
	body := w.Body.String()
	if !strings.Contains(body, `<script src="/app.js"></script>`) || strings.Contains(body, "<script>") {
		t.Error("an inline script in the page")
	}
	if w := get(s.Handler(), "GET", "/app.js", nil, nil); w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") || w.Body.Len() < 1000 {
		t.Errorf("app.js: %d %q %d bytes", w.Code, w.Header().Get("Content-Type"), w.Body.Len())
	}
	if w := get(s.Handler(), "GET", "/icon.svg", nil, nil); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(body, `<link rel="icon" href="/icon.svg"`) {
		t.Errorf("icon.svg: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	// The socket serves them too, for the app of acron.
	if w := get(s.Handler(), "GET", "/logo.svg", nil, nil); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/svg+xml" {
		t.Errorf("logo.svg: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	for _, path := range []string{"/", "/app.js", "/icon.svg", "/logo.svg"} {
		w := httptest.NewRecorder()
		s.LocalHandler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusOK || w.Body.Len() < 1000 {
			t.Errorf("socket %s: %d, %d bytes", path, w.Code, w.Body.Len())
		}
	}
}

func TestLocalHandler(t *testing.T) {
	s, _ := newTestServer()

	// The socket asks for no token and no host.
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/status", nil)
	r.Host = "acron"
	s.LocalHandler().ServeHTTP(w, r)
	if w.Code != http.StatusTeapot {
		t.Errorf("local: status = %d", w.Code)
	}
	// The TCP address does.
	w = httptest.NewRecorder()
	r = httptest.NewRequest("GET", "/api/status", nil)
	r.Host = "127.0.0.1:7319"
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("tcp: status = %d", w.Code)
	}

	// Codes are given on the socket only.
	w = httptest.NewRecorder()
	s.LocalHandler().ServeHTTP(w, httptest.NewRequest("POST", "/local/login-code", nil))
	var res struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || len(res.Code) != 64 {
		t.Fatalf("code: %d %s", w.Code, w.Body)
	}
	if !s.codes.redeem(res.Code, time.Now()) {
		t.Error("the code cannot be used")
	}
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/local/login-code", nil)
	r.Host = "127.0.0.1:7319"
	r.Header.Set("Authorization", "Bearer secret")
	s.Handler().ServeHTTP(w, r)
	if w.Code == http.StatusOK {
		t.Error("the TCP address gave a code")
	}
}

// A request body larger than MaxBodyBytes is refused, with or without its
// length told.
func TestLimitBody(t *testing.T) {
	h := limitBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	send := func(n int, chunked bool) int {
		var body io.Reader = strings.NewReader(strings.Repeat("x", n))
		if chunked {
			body = io.MultiReader(body) // no length
		}
		r := httptest.NewRequest("POST", "/mcp", body)
		if chunked {
			r.ContentLength = -1
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if got := send(MaxBodyBytes, false); got != http.StatusTeapot {
		t.Errorf("at the limit: %d", got)
	}
	if got := send(MaxBodyBytes+1, false); got != http.StatusRequestEntityTooLarge {
		t.Errorf("over the limit: %d", got)
	}
	if got := send(MaxBodyBytes+1, true); got != http.StatusRequestEntityTooLarge {
		t.Errorf("over the limit, no length: %d", got)
	}
}

func TestHealthz(t *testing.T) {
	s, _ := newTestServer()
	var health error
	s.SetHealth(func(context.Context) error { return health })
	for _, h := range []struct {
		name string
		h    http.Handler
	}{{"tcp", s.Handler()}, {"socket", s.LocalHandler()}} {
		health = nil
		// No token and no session: it tells only whether the daemon works.
		w := get(h.h, "GET", "/healthz", nil, nil)
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "ok" {
			t.Errorf("%s: healthy = %d %q", h.name, w.Code, w.Body.String())
		}
		health = errors.New("scheduler_stalled")
		w = get(h.h, "GET", "/healthz", nil, nil)
		if w.Code != http.StatusServiceUnavailable || strings.TrimSpace(w.Body.String()) != "scheduler_stalled" {
			t.Errorf("%s: stalled = %d %q", h.name, w.Code, w.Body.String())
		}
	}
	// It is not a way around the token for the rest.
	if w := get(s.Handler(), "GET", "/api/status", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("status without the token = %d", w.Code)
	}
}

// The health check of a load balancer names the target by its address, not
// by server.url: in server mode, /healthz takes any host, and only /healthz.
func TestHealthzAnyHost(t *testing.T) {
	send := func(s *Server, method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Host = "10.0.1.23:7319"
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	s, _ := newTestServer()
	s.SetPublic("acron.example.internal", "https://acron.example.internal", true)
	var health error
	s.SetHealth(func(context.Context) error { return health })
	if w := send(s, "GET", "/healthz"); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "ok" {
		t.Errorf("healthy = %d %q", w.Code, w.Body.String())
	}
	if w := send(s, "HEAD", "/healthz"); w.Code != http.StatusOK {
		t.Errorf("HEAD = %d", w.Code)
	}
	health = errors.New("scheduler_stalled")
	w := send(s, "GET", "/healthz")
	if w.Code != http.StatusServiceUnavailable || strings.TrimSpace(w.Body.String()) != "scheduler_stalled" {
		t.Errorf("stalled = %d %q", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers = %v", w.Header())
	}
	// The other paths and methods still need the host.
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/status"}, {"GET", "/"}, {"GET", "/instance"}, {"POST", "/healthz"}, {"GET", "/healthz/"},
	} {
		if w := send(s, c.method, c.path); w.Code != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403", c.method, c.path, w.Code)
		}
	}
	// Without server mode, the host is checked as before.
	local, _ := newTestServer()
	if w := send(local, "GET", "/healthz"); w.Code != http.StatusForbidden {
		t.Errorf("not in server mode = %d, want 403", w.Code)
	}
}

// The name of the daemon is told without the token, on TCP and on the
// socket, for the dashboard to show which daemon it is before it logs in;
// the login code tells the URL of the dashboard, for acron ui with only the
// data directory.
func TestInstance(t *testing.T) {
	s, _ := newTestServer()
	s.SetName("staging")
	for _, h := range []struct {
		name string
		h    http.Handler
	}{{"tcp", s.Handler()}, {"socket", s.LocalHandler()}} {
		w := get(h.h, "GET", "/instance", nil, nil)
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); w.Code != http.StatusOK || err != nil || body["name"] != "staging" || body["oidc"] != "" || len(body) != 2 {
			t.Errorf("%s: /instance = %d %q", h.name, w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	s.LocalHandler().ServeHTTP(w, httptest.NewRequest("POST", "/local/login-code", nil))
	var code struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &code); err != nil || code.URL != "http://127.0.0.1:7319" {
		t.Errorf("login code: url %q, %v", code.URL, err)
	}
}

// Two daemons on one machine have their sessions under cookies of their own
// ports, so that a browser logged in to both keeps both: it sends the cookies
// of a host to all its ports, and a login to one replaced the other's.
func TestSessionCookiePerPort(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:7319": "acron_session_7319",
		"[::1]:7329":     "acron_session_7329",
		":8080":          "acron_session_8080",
		"no port":        "acron_session",
	} {
		if got := sessionCookie(addr); got != want {
			t.Errorf("sessionCookie(%q) = %q, want %q", addr, got, want)
		}
	}
	a := New(nil, "secret", "127.0.0.1:7319", newMemSessions())
	b := New(nil, "other", "127.0.0.1:7329", newMemSessions())
	codeA, _ := a.codes.issue(time.Now())
	ca := cookieOf(get(a.Handler(), "GET", "/login?code="+codeA, nil, nil), "acron_session_7319")
	if ca == nil {
		t.Fatal("no cookie of the daemon on 7319")
	}
	codeB, _ := b.codes.issue(time.Now())
	r := httptest.NewRequest("GET", "/login?code="+codeB, nil)
	r.Host = "127.0.0.1:7329"
	w := httptest.NewRecorder()
	b.Handler().ServeHTTP(w, r)
	cb := cookieOf(w, "acron_session_7329")
	if cb == nil {
		t.Fatal("no cookie of the daemon on 7329")
	}
	if ca.Name == cb.Name {
		t.Errorf("both daemons use the cookie %s", ca.Name)
	}
}
