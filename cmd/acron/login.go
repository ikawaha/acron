package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	goahttp "goa.design/goa/v3/http"

	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/robustio"
)

// The CLI on a machine of a person works with the acron of a server as the
// person: `acron login <server.url>` logs them in with the provider of the
// server in a browser (OAuth, the client acron_cli, PKCE, a redirect to
// the loopback), and keeps the tokens of the REST API, which the commands
// then send to the server named by ACRON_SERVER.

// cliClientID is the client of the CLI, which the servers know.
const cliClientID = "acron_cli"

// serverEnv names the server the commands of jobs work with, instead of the
// daemon of this machine.
const serverEnv = "ACRON_SERVER"

// credentials are the tokens of a server, kept in a file the user only reads.
type credentials struct {
	Server       string    `json:"server"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	Scope        string    `json:"scope"`
	TokenURL     string    `json:"token_endpoint"`
	RevokeURL    string    `json:"revocation_endpoint,omitempty"`
}

// noRedirects is the client of the requests of the CLI to a server: it
// follows no redirect, so that a token, a code or its verifier goes only to
// the URL it was sent to (Go's client would send Authorization again on a
// redirect to the same host, from https to http too, and send a form again
// on 307 and 308).
var noRedirects = &http.Client{Timeout: time.Minute, CheckRedirect: stayPut}

func stayPut(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// serverBase reads a URL of a server (server.url): https, or http on the
// loopback (to try a server on this machine); its origin.
func serverBase(v string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(v))
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q: give the URL of the server, such as https://acron.example.internal", v)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"):
	default:
		return "", fmt.Errorf("%q: give an https URL (the tokens must not go over the network in the clear)", v)
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

// credentialsPath is where the tokens of a server are kept: in the
// directory of the configuration of the user, a file a server.
func credentialsPath(base string) (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(base)
	name := strings.NewReplacer(":", "_", "[", "", "]", "").Replace(u.Host)
	return filepath.Join(dir, "acron", "servers", name+".json"), nil
}

func loadCredentials(base string) (credentials, string, error) {
	path, err := credentialsPath(base)
	if err != nil {
		return credentials{}, "", err
	}
	b, err := robustio.ReadFile(path) // another command may be saving it
	if errors.Is(err, os.ErrNotExist) {
		return credentials{}, path, fmt.Errorf("not logged in to %s: run `acron login %s`", base, base)
	}
	if err != nil {
		return credentials{}, path, err
	}
	var c credentials
	if err := json.Unmarshal(b, &c); err != nil || c.Server != base || !underServer(base, c.TokenURL) ||
		(c.RevokeURL != "" && !underServer(base, c.RevokeURL)) {
		return credentials{}, path, fmt.Errorf("%s is not good: run `acron login %s` again", path, base)
	}
	return c, path, nil
}

// underServer reports whether the endpoint u is of the server base, as
// serverMetadata takes them: the tokens go only to the server.
func underServer(base, u string) bool { return strings.HasPrefix(u, base+"/") }

// save writes the credentials for the user only (0600, in a directory of
// 0700, made so again if it was there before), replacing the file at once.
// On Windows, it waits for the commands that are reading the file: a file
// open there cannot be replaced, and the refresh token just given would be
// lost, the one in the file used already.
func (c credentials) save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return robustio.Rename(tmp.Name(), path)
}

// tokenResponse is what the token endpoint answers.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

// postToken sends a request to the token endpoint.
func postToken(ctx context.Context, endpoint string, form url.Values) (tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := noRedirects.Do(req)
	if err != nil {
		return tokenResponse{}, err
	}
	defer res.Body.Close()
	var t tokenResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&t); err != nil {
		return tokenResponse{}, fmt.Errorf("the token endpoint: status %d", res.StatusCode)
	}
	if res.StatusCode != http.StatusOK || t.AccessToken == "" {
		return t, fmt.Errorf("the token endpoint: %s: %s", t.Error, t.Description)
	}
	return t, nil
}

func randomURL(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on the systems Go supports
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// answered is called by the loopback of acron login once it handed an
// answer over, before its handler returns: tests make it slow.
var answered = func() {}

// cmdLogin logs the person in to a server, for the REST API.
func cmdLogin(_ *config.Config, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	readOnly := fs.Bool("read", false, "ask only to see (acron:read); else to change too, as far as server.users lets you")
	noBrowser := fs.Bool("no-browser", false, "print the URL to open instead of opening a browser")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: acron login [-read] <server URL>")
	}
	base, err := serverBase(fs.Arg(0))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	meta, err := serverMetadata(ctx, base)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://%s/callback", ln.Addr())
	verifier, state := randomURL(32), randomURL(16)
	sum := sha256.Sum256([]byte(verifier))
	scope := "acron:write"
	if *readOnly {
		scope = "acron:read"
	}
	q := url.Values{"response_type": {"code"}, "client_id": {cliClientID}, "redirect_uri": {redirect}, "scope": {scope}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {base + "/api"}}
	target := meta.Authorization + "?" + q.Encode()

	type answer struct {
		code string
		err  error
	}
	got := make(chan answer, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		p := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(p.Get("state")), []byte(state)) != 1 {
			// Not of this login: a program of the machine or a page may
			// call the loopback; it neither answers nor ends the login.
			http.Error(w, "this is not the answer of the login under way", http.StatusBadRequest)
			return
		}
		var a answer
		switch {
		case p.Get("iss") != "" && p.Get("iss") != meta.Issuer:
			a.err = errors.New("the answer is of another server (iss)")
		case p.Get("error") != "":
			a.err = fmt.Errorf("the server refused: %s: %s", p.Get("error"), p.Get("error_description"))
		case p.Get("code") == "":
			a.err = errors.New("the answer has no code")
		default:
			a.code = p.Get("code")
		}
		msg := "Logged in to acron. You may close this tab. / acron にログインしました。このタブを閉じてかまいません。"
		if a.err != nil {
			msg = "acron: " + a.err.Error()
		}
		// The page goes out whole before the answer is handed over: the login
		// then ends and closes the server, which would cut off a page still
		// to go, and the browser, asking again, would find no one there.
		page := fmt.Sprintf(`<!doctype html><meta charset="utf-8"><title>acron</title><p>%s</p>`, html.EscapeString(msg))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(page)))
		io.WriteString(w, page)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case got <- a:
		default:
		}
		answered()
	})}
	go srv.Serve(ln)
	defer srv.Close()

	opened := false
	if !*noBrowser {
		opened = openURL(target) == nil
	}
	if opened {
		fmt.Fprintln(stdout, "opened a browser to log in to", base)
	}
	fmt.Fprintln(stdout, "if no browser opened, open this URL:\n"+target)
	var a answer
	select {
	case a = <-got:
	case <-ctx.Done():
		return errors.New("no answer within 5 minutes; run acron login again")
	}
	if a.err != nil {
		return a.err
	}
	t, err := postToken(ctx, meta.Token, url.Values{"grant_type": {"authorization_code"}, "code": {a.code}, "redirect_uri": {redirect},
		"client_id": {cliClientID}, "code_verifier": {verifier}, "resource": {base + "/api"}})
	if err != nil {
		return err
	}
	c := credentials{Server: base, AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, Scope: t.Scope,
		ExpiresAt: time.Now().Add(time.Duration(t.ExpiresIn) * time.Second), TokenURL: meta.Token, RevokeURL: meta.Revocation}
	path, err := credentialsPath(base)
	if err != nil {
		return err
	}
	if err := c.save(path); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "logged in to %s (%s); the tokens are in %s\nwork with it: %s=%s acron ls\n", base, t.Scope, path, serverEnv, base)
	return nil
}

// authServer is what a server tells of its authorization server.
type authServer struct {
	Issuer        string `json:"issuer"`
	Authorization string `json:"authorization_endpoint"`
	Token         string `json:"token_endpoint"`
	Revocation    string `json:"revocation_endpoint"`
}

func serverMetadata(ctx context.Context, base string) (authServer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return authServer{}, err
	}
	res, err := noRedirects.Do(req)
	if err != nil {
		return authServer{}, fmt.Errorf("reach %s: %w", base, err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return authServer{}, fmt.Errorf("%s does not log people in with OAuth (server.oidc of its config.yaml)", base)
	}
	var m authServer
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&m); err != nil || res.StatusCode != http.StatusOK {
		return authServer{}, fmt.Errorf("the metadata of %s: status %d", base, res.StatusCode)
	}
	// The endpoints must be of the server asked (RFC 8414 3.3).
	if m.Issuer != base || !underServer(base, m.Authorization) || !underServer(base, m.Token) ||
		(m.Revocation != "" && !underServer(base, m.Revocation)) {
		return authServer{}, fmt.Errorf("the metadata of %s names another server (%s)", base, m.Issuer)
	}
	return m, nil
}

// openURL opens u in the browser of the user.
func openURL(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	return cmd.Run()
}

// cmdLogout takes back the tokens of a server and forgets them.
func cmdLogout(_ *config.Config, args []string) error {
	v := os.Getenv(serverEnv)
	switch {
	case len(args) == 1:
		v = args[0]
	case len(args) > 1 || v == "":
		return fmt.Errorf("usage: acron logout <server URL> (or with %s)", serverEnv)
	}
	base, err := serverBase(v)
	if err != nil {
		return err
	}
	c, path, err := loadCredentials(base)
	if err != nil {
		return err
	}
	if c.RevokeURL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.RevokeURL,
			strings.NewReader(url.Values{"token": {c.RefreshToken}, "client_id": {cliClientID}}.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if res, err := noRedirects.Do(req); err != nil {
				fmt.Fprintln(stdout, "could not take back the tokens at the server (they expire by themselves):", err)
			} else {
				res.Body.Close()
			}
		}
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "logged out of", base)
	return nil
}

// apiHTTP is daemonHTTP for the commands of jobs: to the server of
// ACRON_SERVER, as the person logged in there (acron login), when it is set.
func apiHTTP(cfg *config.Config, timeout time.Duration) (goahttp.Doer, string, error) {
	v := os.Getenv(serverEnv)
	if v == "" {
		return daemonHTTP(cfg, timeout)
	}
	base, err := serverBase(v)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", serverEnv, err)
	}
	if _, _, err := loadCredentials(base); err != nil {
		return nil, "", err
	}
	u, _ := url.Parse(base)
	return &remote{base: u, client: &http.Client{Timeout: timeout, CheckRedirect: stayPut}}, localHost, nil
}

// remote sends the requests made for the daemon to a server, with the
// access token of the person, refreshed when it expires.
type remote struct {
	base   *url.URL
	client *http.Client
}

func (r *remote) Do(req *http.Request) (*http.Response, error) {
	token, err := r.token(req.Context())
	if err != nil {
		return nil, err
	}
	req.URL.Scheme, req.URL.Host, req.Host = r.base.Scheme, r.base.Host, r.base.Host
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := r.client.Do(req)
	if err == nil && res.StatusCode == http.StatusUnauthorized {
		res.Body.Close()
		return nil, fmt.Errorf("the server %s did not take the login: run `acron login %s` again", r.base, r.base)
	}
	return res, err
}

// token is an access token that is good for a minute at least: the one
// kept, or a new one for the refresh token, while holding a lock on the
// file, so that commands at once do not both use the refresh token (the
// server would take the second use for a theft, and log the person out).
func (r *remote) token(ctx context.Context) (string, error) {
	base := r.base.String()
	c, path, err := loadCredentials(base)
	if err != nil {
		return "", err
	}
	if time.Until(c.ExpiresAt) > time.Minute {
		return c.AccessToken, nil
	}
	unlock, err := lockFile(path + ".lock")
	if err != nil {
		return "", err
	}
	defer unlock()
	if c, _, err = loadCredentials(base); err != nil { // another command may have refreshed
		return "", err
	}
	if time.Until(c.ExpiresAt) > time.Minute {
		return c.AccessToken, nil
	}
	t, err := postToken(ctx, c.TokenURL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.RefreshToken}, "client_id": {cliClientID}})
	if err != nil {
		return "", fmt.Errorf("refresh the login to %s (%v): run `acron login %s` again", base, err, base)
	}
	c.AccessToken, c.RefreshToken, c.Scope = t.AccessToken, t.RefreshToken, t.Scope
	c.ExpiresAt = time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)
	if err := c.save(path); err != nil {
		return "", err
	}
	return c.AccessToken, nil
}
