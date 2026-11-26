package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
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
	h := loginHandler("secret")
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
