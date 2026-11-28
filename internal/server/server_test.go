package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGuard(t *testing.T) {
	const token = "secret"
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := guard(ok, token, "127.0.0.1:7319")

	tests := []struct {
		name   string
		method string
		path   string
		host   string
		header map[string]string
		cookie string
		want   int
	}{
		{"bearer", "GET", "/api/jobs", "127.0.0.1:7319", map[string]string{"Authorization": "Bearer secret"}, "", http.StatusTeapot},
		{"localhost host", "GET", "/api/jobs", "localhost:7319", map[string]string{"Authorization": "Bearer secret"}, "", http.StatusTeapot},
		{"wrong bearer", "GET", "/api/jobs", "127.0.0.1:7319", map[string]string{"Authorization": "Bearer nope"}, "", http.StatusUnauthorized},
		{"no token", "POST", "/mcp", "127.0.0.1:7319", nil, "", http.StatusUnauthorized},
		{"other host (DNS rebinding)", "GET", "/api/jobs", "evil.example:7319", map[string]string{"Authorization": "Bearer secret"}, "", http.StatusForbidden},
		{"other port", "GET", "/api/jobs", "127.0.0.1:80", map[string]string{"Authorization": "Bearer secret"}, "", http.StatusForbidden},
		{"cookie GET", "GET", "/api/jobs", "127.0.0.1:7319", nil, token, http.StatusTeapot},
		{"cookie POST without header", "POST", "/api/jobs/x/run", "127.0.0.1:7319", nil, token, http.StatusForbidden},
		{"cookie POST with header", "POST", "/api/jobs/x/run", "127.0.0.1:7319", map[string]string{csrfHeader: "1"}, token, http.StatusTeapot},
		{"wrong cookie", "GET", "/api/jobs", "127.0.0.1:7319", nil, "nope", http.StatusUnauthorized},
		{"dashboard page without token", "GET", "/", "127.0.0.1:7319", nil, "", http.StatusTeapot},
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
		})
	}
}

func TestLogin(t *testing.T) {
	h := loginHandler("secret", newLoginCodes())
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("GET", "/login?token=nope", nil))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("wrong token: status = %d", w.Code)
	}
	w = httptest.NewRecorder()
	h(w, httptest.NewRequest("GET", "/login?token=secret", nil))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Errorf("status = %d, location = %q", w.Code, w.Header().Get("Location"))
	}
	c := w.Result().Cookies()
	if len(c) != 1 || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie = %+v", c)
	}
}

func TestLoginCode(t *testing.T) {
	codes := newLoginCodes()
	h := loginHandler("secret", codes)
	login := func(q string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest("GET", "/login?"+q, nil))
		return w
	}
	now := time.Now()
	code, err := codes.issue(now)
	if err != nil {
		t.Fatal(err)
	}
	w := login("code=" + code)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", w.Code)
	}
	if c := w.Result().Cookies(); len(c) != 1 || c[0].Value != "secret" {
		t.Errorf("cookie = %+v", c)
	}
	if w := login("code=" + code); w.Code != http.StatusUnauthorized {
		t.Errorf("second use: status = %d", w.Code)
	}
	if w := login("code=nope"); w.Code != http.StatusUnauthorized {
		t.Errorf("unknown code: status = %d", w.Code)
	}
	if w := login(""); w.Code != http.StatusUnauthorized {
		t.Errorf("nothing: status = %d", w.Code)
	}
	old, _ := codes.issue(now.Add(-2 * loginCodeTTL))
	if w := login("code=" + old); w.Code != http.StatusUnauthorized {
		t.Errorf("expired code: status = %d", w.Code)
	}
}

func TestLocalHandler(t *testing.T) {
	s := &Server{api: http.NewServeMux(), token: "secret", addr: "127.0.0.1:7319", codes: newLoginCodes()}
	s.api.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })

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
