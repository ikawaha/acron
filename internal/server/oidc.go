package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/ikawaha/acron/internal/config"
	"golang.org/x/oauth2"
)

// The login of the people of the dashboard with an OpenID Connect provider
// (Google, say), with acron as its client: GET /login/oidc sends the browser
// to the provider with a state, a nonce and PKCE; the provider sends it back
// to GET /login/oidc/callback with a code, which acron exchanges for an ID
// token. The daemon keeps nothing of a login begun: the state, the nonce and
// the verifier of PKCE go in a cookie of the browser, signed with a key of
// the daemon, so that logins begun by anyone take no room. acron checks the token (the signature, the issuer, the audience and
// the expiry by go-oidc; the nonce, a verified address and the domain of
// Workspace here) and starts a session of the person, whose role comes from
// server.users at each request.

const (
	// oidcLoginTTL is how long a login may take at the provider.
	oidcLoginTTL     = 10 * time.Minute
	oidcPath         = "/login/oidc"
	oidcCallbackPath = "/login/oidc/callback"
)

// oidcLogin is the client of acron at the provider, and the logins begun.
type oidcLogin struct {
	issuer, clientID, secret, domain string
	// redirect is the URL of the callback, under server.url.
	redirect string
	// client is the HTTP client to the provider (a test sets its own).
	client *http.Client
	now    func() time.Time

	// key signs the cookies of the logins begun; made when the daemon starts.
	key []byte

	mu       sync.Mutex
	provider *oidc.Provider // read at the first login, kept once it is read
}

// pendingLogin is a login sent to the provider, kept in the cookie of the
// browser that began it.
type pendingLogin struct {
	state, nonce, verifier string
	// next is where the browser goes after the login: an authorization
	// request of an MCP client, or the dashboard ("").
	next string
	exp  time.Time
}

// SetOIDC makes the dashboard log the people in with the OpenID Connect
// provider of issuer, with acron as the client clientID (secret); the ID
// token must tell a verified address, of the domain of Workspace domain
// unless domain is "" (any account, each person of SetRoles by address).
// base is the URL the people reach acron at (server.url); the provider sends
// them back to base/login/oidc/callback. The role of each comes from the
// roles of SetRoles.
func (s *Server) SetOIDC(issuer, clientID, secret, domain, base string) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err) // crypto/rand does not fail
	}
	s.oidc = &oidcLogin{issuer: issuer, clientID: clientID, secret: secret, domain: strings.ToLower(domain),
		redirect: strings.TrimRight(base, "/") + oidcCallbackPath,
		client:   &http.Client{Timeout: 10 * time.Second}, now: time.Now, key: key}
}

// oidcName is how the dashboard names the provider on its button: Google
// for Google, else the host of the issuer; "" for none.
func (s *Server) oidcName() string {
	if s.oidc == nil {
		return ""
	}
	u, err := url.Parse(s.oidc.issuer)
	if err != nil {
		return "OIDC"
	}
	if u.Host == "accounts.google.com" {
		return "Google"
	}
	return u.Host
}

func (o *oidcLogin) ctx(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, o.client)
}

// config reads what the provider tells of itself (once), and is the client
// of acron at it.
func (o *oidcLogin) config(ctx context.Context) (*oidc.Provider, *oauth2.Config, error) {
	o.mu.Lock()
	p := o.provider
	o.mu.Unlock()
	if p == nil {
		var err error
		if p, err = oidc.NewProvider(o.ctx(ctx), o.issuer); err != nil {
			return nil, nil, err
		}
		o.mu.Lock()
		o.provider = p
		o.mu.Unlock()
	}
	return p, &oauth2.Config{ClientID: o.clientID, ClientSecret: o.secret, Endpoint: p.Endpoint(),
		RedirectURL: o.redirect, Scopes: []string{oidc.ScopeOpenID, "email"}}, nil
}

// seal is the value of the cookie of a login: its fields and their HMAC.
func (o *oidcLogin) seal(l pendingLogin) string {
	body := base64.RawURLEncoding.EncodeToString([]byte(l.state + "\n" + l.nonce + "\n" + l.verifier + "\n" + l.next + "\n" + strconv.FormatInt(l.exp.Unix(), 10)))
	m := hmac.New(sha256.New, o.key)
	m.Write([]byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// open reads the cookie of a login: signed by this daemon and in time.
func (o *oidcLogin) open(v string) (pendingLogin, bool) {
	body, sig, ok := strings.Cut(v, ".")
	if !ok {
		return pendingLogin{}, false
	}
	m := hmac.New(sha256.New, o.key)
	m.Write([]byte(body))
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, m.Sum(nil)) {
		return pendingLogin{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return pendingLogin{}, false
	}
	f := strings.Split(string(raw), "\n")
	if len(f) != 5 {
		return pendingLogin{}, false
	}
	exp, err := strconv.ParseInt(f[4], 10, 64)
	if err != nil || o.now().Unix() >= exp {
		return pendingLogin{}, false
	}
	return pendingLogin{state: f[0], nonce: f[1], verifier: f[2], next: f[3], exp: time.Unix(exp, 0)}, true
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// stateCookie is the cookie that binds a login to the browser that began
// it: SameSite=Lax, as the provider sends the browser back from its site.
// Over HTTPS, it is __Secure- (not __Host-, which needs Path=/: it goes to
// the callback only).
func (s *Server) stateCookie() string {
	name := strings.TrimPrefix(s.cookie, hostPrefix) + "_oidc"
	if s.secure {
		name = securePrefix + name
	}
	return name
}

// loginNext is where a login goes on to: only an authorization request of
// this site (an MCP client asked, and the person logs in first), else the
// dashboard, so that the login is no open redirect.
func loginNext(v string) string {
	if strings.HasPrefix(v, "/oauth/authorize?") && len(v) <= 4096 && !strings.ContainsAny(v, "\r\n\\") {
		return v
	}
	return ""
}

// oidcStart sends the browser to the provider (GET /login/oidc).
func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) {
	o := s.oidc
	if o == nil {
		http.NotFound(w, r)
		return
	}
	_, conf, err := o.config(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "read the OIDC provider", "issuer", o.issuer, "error", err)
		http.Error(w, "cannot reach the login provider; try again later", http.StatusBadGateway)
		return
	}
	state, err1 := randomHex(32)
	nonce, err2 := randomHex(32)
	if err := errors.Join(err1, err2); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	verifier := oauth2.GenerateVerifier()
	l := pendingLogin{state: state, nonce: nonce, verifier: verifier, next: loginNext(r.URL.Query().Get("next")), exp: o.now().Add(oidcLoginTTL)}
	http.SetCookie(w, &http.Cookie{Name: s.stateCookie(), Value: o.seal(l), Path: oidcCallbackPath, MaxAge: int(oidcLoginTTL / time.Second),
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode})
	opts := []oauth2.AuthCodeOption{oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("prompt", "select_account")}
	if o.domain != "" {
		// Google shows the accounts of the domain only; the ID token is checked anyway.
		opts = append(opts, oauth2.SetAuthURLParam("hd", o.domain))
	}
	http.Redirect(w, r, conf.AuthCodeURL(state, opts...), http.StatusFound)
}

// idClaims are the claims of the ID token that acron reads.
type idClaims struct {
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	HostedDomain  string `json:"hd"`
}

// oidcCallback ends a login (GET /login/oidc/callback): the state of the
// browser, the code, the ID token and the person, then a session.
func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	o := s.oidc
	if o == nil {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	fail := func(status int, msg string, args ...any) {
		slog.WarnContext(r.Context(), "a login with the OIDC provider failed", append([]any{"reason", msg}, args...)...)
		http.Error(w, msg+"; log in again", status)
	}
	// The state is used once, whatever comes of it.
	http.SetCookie(w, &http.Cookie{Name: s.stateCookie(), Value: "", Path: oidcCallbackPath, MaxAge: -1,
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode})
	state := q.Get("state")
	c, err := r.Cookie(s.stateCookie())
	if state == "" || err != nil {
		fail(http.StatusBadRequest, "the login was not begun in this browser")
		return
	}
	l, ok := o.open(c.Value)
	if !ok {
		fail(http.StatusBadRequest, "the login is unknown or took too long")
		return
	}
	if subtle.ConstantTimeCompare([]byte(l.state), []byte(state)) != 1 {
		fail(http.StatusBadRequest, "the login was not begun in this browser")
		return
	}
	if e := q.Get("error"); e != "" {
		fail(http.StatusUnauthorized, "the provider refused the login", "error", e)
		return
	}
	code := q.Get("code")
	if code == "" {
		fail(http.StatusBadRequest, "the provider gave no code")
		return
	}
	p, conf, err := o.config(r.Context())
	if err != nil {
		fail(http.StatusBadGateway, "cannot reach the login provider", "error", err)
		return
	}
	ctx := o.ctx(r.Context())
	tok, err := conf.Exchange(ctx, code, oauth2.VerifierOption(l.verifier))
	if err != nil {
		fail(http.StatusUnauthorized, "the provider did not take the code", "error", err)
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		fail(http.StatusUnauthorized, "the provider gave no ID token")
		return
	}
	idt, err := p.VerifierContext(ctx, &oidc.Config{ClientID: o.clientID, Now: o.now}).Verify(ctx, raw)
	if err != nil {
		fail(http.StatusUnauthorized, "the ID token is not good", "error", err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(l.nonce)) != 1 {
		fail(http.StatusUnauthorized, "the ID token is not of this login")
		return
	}
	var claims idClaims
	if err := idt.Claims(&claims); err != nil {
		fail(http.StatusUnauthorized, "the ID token is not good", "error", err)
		return
	}
	email, ascii := config.LowerEmail(claims.Email)
	switch {
	case email == "":
		fail(http.StatusUnauthorized, "the ID token tells no e-mail address")
		return
	case !ascii:
		fail(http.StatusForbidden, fmt.Sprintf("the e-mail address %q is not of ASCII characters", email))
		return
	case !claims.EmailVerified:
		fail(http.StatusUnauthorized, "the provider did not verify the e-mail address "+email)
		return
	case o.domain != "" && strings.ToLower(claims.HostedDomain) != o.domain:
		fail(http.StatusForbidden, fmt.Sprintf("%s is not of the domain %s", email, o.domain))
		return
	}
	if s.roleOf == nil || s.roleOf(email) == "" {
		fail(http.StatusForbidden, fmt.Sprintf("%s is not in server.users of acron", email))
		return
	}
	value, err := randomHex(32)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	now := time.Now()
	if err := s.sessions.CreateSession(r.Context(), sessionHash(value), email, now, now.Add(sessionTTL)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.setSessionCookie(w, value, sessionTTL)
	slog.InfoContext(r.Context(), "logged in with the OIDC provider", "email", email, "role", s.roleOf(email))
	// Not a redirect: the browser came from the site of the provider, and a
	// cookie of SameSite=Strict may not go with the next request of that
	// navigation. A page of this site moves on, and its request carries it.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	next := loginNext(l.next)
	if next == "" {
		next = "/"
	}
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=%s"><title>acron</title><p>%s <a href="%s">acron</a></p>`,
		html.EscapeString(next), html.EscapeString("logged in as "+email+":"), html.EscapeString(next))
}
