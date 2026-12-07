package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ikawaha/acron/internal/config"
)

// fakeDaemon serves h on a socket in a temporary data directory, as the
// daemon does, and gives a daemon client for it.
func fakeDaemon(t *testing.T, h http.Handler) *daemon {
	t.Helper()
	home, err := os.MkdirTemp("", "aa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	cfg := &config.Config{Home: home, Addr: "127.0.0.1:7319"}
	ln, err := net.Listen("unix", cfg.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return newDaemon(cfg)
}

func TestProxy(t *testing.T) {
	var got *http.Request
	d := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		io.WriteString(w, "page "+r.URL.Path)
	}))
	down := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "down") })
	p := d.proxy(down)
	r := httptest.NewRequest("POST", "http://wails.localhost/api/jobs/a/run", nil)
	r.Header.Set("Cookie", "x=y")
	r.Header.Set("Origin", "wails://wails.localhost")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Body.String() != "page /api/jobs/a/run" || got.Host != socketHost || got.Header.Get("Cookie") != "" || got.Header.Get("Origin") != "" || got.Method != "POST" {
		t.Errorf("proxied: %q, host %q, headers %v", w.Body, got.Host, got.Header)
	}

	// The daemon down (no socket): the page says so, the API fails.
	p = newDaemon(&config.Config{Home: t.TempDir()}).proxy(down)
	w = httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("GET", "http://wails.localhost/", nil))
	if w.Body.String() != "down" {
		t.Errorf("page while down: %q", w.Body)
	}
	w = httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("GET", "http://wails.localhost/api/status", nil))
	if w.Code != http.StatusBadGateway {
		t.Errorf("API while down: %d", w.Code)
	}
}

func TestStatusAndEvents(t *testing.T) {
	d := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			json.NewEncoder(w).Encode(map[string]any{"failing": 3, "acknowledged": 1, "blocked": []any{map[string]any{"job": "x"}}, "lang": "ja",
				"warnings": []any{map[string]any{"kind": "scheduler_stalled"}}})
		case "/api/events":
			if r.URL.Query().Get("after") == "" {
				json.NewEncoder(w).Encode(map[string]any{"events": []any{map[string]any{"id": 9}}, "last_id": 9})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"events": []any{map[string]any{"id": 10, "kind": "failed", "job": "a", "text": "失敗しました"}}, "last_id": 10})
		case "/local/login-code":
			json.NewEncoder(w).Encode(map[string]any{"code": "c0de"})
		}
	}))
	ctx := context.Background()
	st, err := d.status(ctx)
	if err != nil || st.Failing != 2 || st.Blocked != 1 || !st.Stalled || st.Lang != "ja" || st.Attention() != 3 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if label, tip := trayText(st, textsFor("ja")); label != "!" || !strings.Contains(tip, "スケジューラ") {
		t.Errorf("tray while stalled: %q %q", label, tip)
	}
	st.Stalled = false
	if label, tip := trayText(st, textsFor("en")); label != "3" || tip != "acron: 2 failing, 1 cannot start" {
		t.Errorf("tray: %q %q", label, tip)
	}
	if label, _ := trayText(status{}, textsFor("en")); label != "" {
		t.Errorf("tray with nothing to see to: %q", label)
	}

	// The first read tells of nothing: the events before the app are old.
	evs, last, err := d.events(ctx, -1)
	if err != nil || len(evs) != 0 || last != 9 {
		t.Errorf("first events: %v %d %v", evs, last, err)
	}
	evs, last, err = d.events(ctx, 9)
	if err != nil || len(evs) != 1 || last != 10 {
		t.Fatalf("events: %v %d %v", evs, last, err)
	}
	n := notificationOf(evs[0])
	if n.Title != "a" || n.Body != "失敗しました" || n.Data["job"] != "a" || n.ID != "acron-event-10" {
		t.Errorf("notification: %+v", n)
	}

	u, err := d.loginURL(ctx, "#jobs/a")
	if err != nil || u != "http://127.0.0.1:7319/login?code=c0de#jobs/a" {
		t.Errorf("login URL: %q %v", u, err)
	}
	if _, err := d.loginURL(ctx, "javascript:alert(1)"); err == nil {
		t.Error("a login URL for a page that is not of the dashboard")
	}
}

func TestJobPage(t *testing.T) {
	for job, want := range map[string]string{"": "/#compact", "pr-review": "/#job/pr-review", "a b": "/#compact", "x/../y": "/#job/x%2F..%2Fy"} {
		if got := jobPage(job); got != want {
			t.Errorf("jobPage(%q) = %q, want %q", job, got, want)
		}
	}
}

func TestValidHash(t *testing.T) {
	for _, h := range []string{"#jobs", "#jobs/a-b_c", "#jobs/a/12", "#queue", "#timeline", "#compact", "#state/failing", "#jobs/%E3%81%82"} {
		if !validHash(h) {
			t.Errorf("%q refused", h)
		}
	}
	for _, h := range []string{"", "jobs", "#", "#evil", "#jobs?x=1", "#jobs/<script>", "#jobs/a b", "#jobs\n", "#" + strings.Repeat("a", 400)} {
		if validHash(h) {
			t.Errorf("%q taken", h)
		}
	}
}

func TestSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acron", "app.json")
	s := loadSettingsFrom(path)
	if s.Width != 0 || s.OnTop {
		t.Fatalf("defaults: %+v", s)
	}
	s.X, s.Y, s.Width, s.Height, s.OnTop = 10, 20, 400, 800, true
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	got := loadSettingsFrom(path)
	if got.X != 10 || got.Y != 20 || got.Width != 400 || got.Height != 800 || !got.OnTop {
		t.Errorf("loaded %+v", got)
	}
	os.WriteFile(path, []byte("{broken"), 0o600)
	if got := loadSettingsFrom(path); got.Width != 0 {
		t.Errorf("a broken file: %+v", got)
	}
}

func TestTrayIcon(t *testing.T) {
	b := trayIcon()
	if len(b) < 100 || string(b[1:4]) != "PNG" {
		t.Errorf("icon: %d bytes", len(b))
	}
}

func TestTexts(t *testing.T) {
	if textsFor("ja").quit == textsFor("en").quit || langOf("ja_JP.UTF-8") != "ja" || langOf("en-US") != "en" {
		t.Error("texts")
	}
}

func TestNotifies(t *testing.T) {
	for kind, want := range map[string]bool{"failed": true, "recovered": true, "slow": true, "missed": false} {
		if got := notifies(event{Kind: kind}); got != want {
			t.Errorf("notifies(%s) = %v", kind, got)
		}
	}
}
