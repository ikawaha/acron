package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestServerBase(t *testing.T) {
	for in, want := range map[string]string{
		"https://Acron.Example.internal":      "https://acron.example.internal",
		"https://acron.example.internal/":     "https://acron.example.internal",
		"https://acron.example.internal:8443": "https://acron.example.internal:8443",
		"http://127.0.0.1:7319":               "http://127.0.0.1:7319",
		"http://localhost:7319":               "http://localhost:7319",
		"http://acron.example.internal":       "",
		"https://acron.example.internal/x":    "",
		"https://u@acron.example.internal":    "",
		"acron.example.internal":              "",
	} {
		got, err := serverBase(in)
		if got != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
}

// fakeAS is an authorization server and a REST API of acron, as the CLI
// sees them.
type fakeAS struct {
	*httptest.Server
	mu        sync.Mutex
	challenge string
	refresh   string // the refresh token that is good now
	n         int    // tokens given
	refreshes atomic.Int32
	revoked   []string
	reused    atomic.Bool
}

func newFakeAS(t *testing.T) *fakeAS {
	f := &fakeAS{}
	mux := http.NewServeMux()
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	give := func(w http.ResponseWriter) {
		f.n++
		f.refresh = fmt.Sprintf("rt%d", f.n)
		json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("at%d", f.n), "refresh_token": f.refresh, "expires_in": 3600, "scope": "acron:write"})
	}
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"issuer": f.URL, "authorization_endpoint": f.URL + "/oauth/authorize",
			"token_endpoint": f.URL + "/oauth/token", "revocation_endpoint": f.URL + "/oauth/revoke"})
	})
	mux.HandleFunc("GET /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != cliClientID || q.Get("resource") != f.URL+"/api" || q.Get("code_challenge_method") != "S256" || q.Get("scope") != "acron:write" {
			http.Error(w, "bad request "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.challenge = q.Get("code_challenge")
		f.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {"c1"}, "state": {q.Get("state")}, "iss": {f.URL}}.Encode(), http.StatusFound)
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if r.PostForm.Get("code") != "c1" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge || r.PostForm.Get("resource") != f.URL+"/api" {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			give(w)
		case "refresh_token":
			f.refreshes.Add(1)
			if r.PostForm.Get("refresh_token") != f.refresh {
				f.reused.Store(true)
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "used already"})
				return
			}
			time.Sleep(50 * time.Millisecond) // so that commands at once overlap
			give(w)
		}
	})
	mux.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		f.revoked = append(f.revoked, r.PostForm.Get("token")+"/"+r.PostForm.Get("client_id"))
		f.mu.Unlock()
	})
	mux.HandleFunc("GET /api/moved", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/api/status", http.StatusFound)
	})
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer at") || r.Host != strings.TrimPrefix(f.URL, "http://") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, r.Header.Get("Authorization"))
	})
	return f
}

// lines is a writer that hands each line written to a channel.
type lines chan string

func (l lines) Write(b []byte) (int, error) {
	for _, v := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		l <- v
	}
	return len(b), nil
}

func TestLoginAndRemote(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("APPDATA", home)
	as := newFakeAS(t)

	out := make(lines, 100)
	old := stdout
	stdout = out
	t.Cleanup(func() { stdout = old })
	done := make(chan error, 1)
	go func() { done <- cmdLogin(nil, []string{"-no-browser", as.URL}) }()
	var target string
	for target == "" {
		select {
		case l := <-out:
			if strings.HasPrefix(l, as.URL+"/oauth/authorize?") {
				target = l
			}
		case err := <-done:
			t.Fatalf("login ended: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("no URL to open")
		}
	}
	// Another program calls the loopback first, without the state of the
	// login: it gets nothing, and the login goes on.
	u, _ := url.Parse(target)
	cb := u.Query().Get("redirect_uri")
	for _, q := range []string{"?code=evil&state=other", "?error=access_denied", ""} {
		if res, err := http.Get(cb + q); err != nil || res.StatusCode != http.StatusBadRequest {
			t.Fatalf("an answer not of the login %q: %v %v", q, res, err)
		} else {
			res.Body.Close()
		}
	}
	select {
	case err := <-done:
		t.Fatalf("the login ended on an answer not of it: %v", err)
	default:
	}
	// The browser: the server sends it back to the CLI on the loopback,
	// which shows it the page of the answer, though the login goes on with
	// the answer, and ends, before the page goes out.
	slow := make(chan struct{})
	answered = func() { defer close(slow); time.Sleep(200 * time.Millisecond) }
	t.Cleanup(func() {
		// The handler goes on after the login ended: it is done with the
		// hook once it closed slow.
		select {
		case <-slow:
		case <-time.After(10 * time.Second):
		}
		answered = func() {}
	})
	res, err := http.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || !strings.Contains(string(page), "Logged in to acron") {
		t.Errorf("the page of the answer: %q %v", page, err)
	}
	if err := <-done; err != nil {
		t.Fatalf("login: %v", err)
	}
	path, _ := credentialsPath(as.URL)
	if fi, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("the file of the tokens: %v %v", fi, err)
	}
	c, _, err := loadCredentials(as.URL)
	if err != nil || c.AccessToken != "at1" || c.RefreshToken != "rt1" {
		t.Fatalf("credentials: %+v %v", c, err)
	}

	// The commands go to the server with the token.
	t.Setenv(serverEnv, as.URL)
	get := func() (string, error) {
		doer, host, err := apiHTTP(nil, 10*time.Second)
		if err != nil {
			return "", err
		}
		req, _ := http.NewRequest(http.MethodGet, "http://"+host+"/api/status", nil)
		res, err := doer.Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		b := new(strings.Builder)
		fmt.Fprint(b, res.StatusCode, " ")
		buf := make([]byte, 100)
		n, _ := res.Body.Read(buf)
		b.Write(buf[:n])
		return b.String(), nil
	}
	if got, err := get(); err != nil || got != "200 Bearer at1" {
		t.Fatalf("GET: %q %v", got, err)
	}

	// A redirect is not followed: the token goes only where it was sent.
	doer, host, _ := apiHTTP(nil, 10*time.Second)
	req, _ := http.NewRequest(http.MethodGet, "http://"+host+"/api/moved", nil)
	if res, err := doer.Do(req); err != nil || res.StatusCode != http.StatusFound {
		t.Errorf("a redirect: %v %v", res, err)
	} else {
		res.Body.Close()
	}

	// Expired: commands at once refresh it once, under the lock.
	c.ExpiresAt = time.Now().Add(-time.Minute)
	c.save(path)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := get(); err != nil || got != "200 Bearer at2" {
				t.Errorf("GET after the expiry: %q %v", got, err)
			}
		}()
	}
	wg.Wait()
	if n := as.refreshes.Load(); n != 1 || as.reused.Load() {
		t.Errorf("refreshes: %d, reused %v", n, as.reused.Load())
	}
	if c, _, _ := loadCredentials(as.URL); c.RefreshToken != "rt2" {
		t.Errorf("the new refresh token is not kept: %+v", c)
	}

	// A token the server does not take: log in again.
	c, _, _ = loadCredentials(as.URL)
	c.AccessToken = "bad"
	c.save(path)
	if _, err := get(); err == nil || !strings.Contains(err.Error(), "acron login") {
		t.Errorf("a token not taken: %v", err)
	}

	// Logging out takes back the refresh token and forgets the file.
	if err := cmdLogout(nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(as.revoked) != 1 || as.revoked[0] != "rt2/"+cliClientID {
		t.Errorf("revoked: %v", as.revoked)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the file is kept: %v", err)
	}
	if _, err := get(); err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Errorf("after the logout: %v", err)
	}
}

// The file of the tokens is the user's own: its directory is made 0700
// again, the lock does not follow a link, and the endpoints read from it
// must be of the server.
func TestCredentialsOfTheUserAndTheServer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("APPDATA", home)
	base := "https://acron.example.internal"
	path, _ := credentialsPath(base)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	c := credentials{Server: base, AccessToken: "at", RefreshToken: "rt", TokenURL: base + "/oauth/token"}
	if err := c.save(path); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Dir(path)); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Errorf("the directory: %v", fi.Mode())
	}
	if _, _, err := loadCredentials(base); err != nil {
		t.Errorf("load: %v", err)
	}
	for _, bad := range []credentials{
		{Server: base, TokenURL: "https://evil.example/oauth/token"},
		{Server: base, TokenURL: base + ".evil.example/oauth/token"},
		{Server: base, TokenURL: base + "/oauth/token", RevokeURL: "https://evil.example/oauth/revoke"},
	} {
		bad.save(path)
		if _, _, err := loadCredentials(base); err == nil {
			t.Errorf("an endpoint not of the server taken: %+v", bad)
		}
	}
	if runtime.GOOS != "windows" {
		elsewhere := filepath.Join(t.TempDir(), "x")
		if err := os.Symlink(elsewhere, path+".lock"); err != nil {
			t.Fatal(err)
		}
		if unlock, err := lockFile(path + ".lock"); err == nil {
			unlock()
			t.Error("the lock followed a link")
		}
		if _, err := os.Stat(elsewhere); !os.IsNotExist(err) {
			t.Errorf("a file made through the link: %v", err)
		}
	}
}

// The metadata of a server must name the server itself.
func TestServerMetadataOfAnother(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"issuer": "https://evil.example", "authorization_endpoint": "https://evil.example/a", "token_endpoint": "https://evil.example/t"})
	}))
	defer srv.Close()
	if _, err := serverMetadata(t.Context(), srv.URL); err == nil {
		t.Error("taken")
	}
}

// The token endpoint does not get the form again elsewhere on a redirect.
func TestPostTokenFollowsNoRedirect(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	if _, err := postToken(t.Context(), srv.URL+"/oauth/token", url.Values{"refresh_token": {"rt"}}); err == nil {
		t.Error("a redirect taken as an answer")
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("the form was sent again to the redirect: %d", n)
	}
}
