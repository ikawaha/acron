package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// pausingStore holds the next rotation of tokens (the save of the tokens of
// a refresh) until it is let go, so that a test may take the family back
// in between.
type pausingStore struct {
	*store.Store
	held    chan struct{}
	release chan struct{}
}

func (p *pausingStore) hold() {
	if p.held != nil {
		held := p.held
		p.held = nil
		close(held)
		<-p.release
	}
}

func (p *pausingStore) CreateOAuthTokens(ctx context.Context, now time.Time, ts ...store.OAuthToken) error {
	p.hold()
	return p.Store.CreateOAuthTokens(ctx, now, ts...)
}

func (p *pausingStore) RotateOAuthTokens(ctx context.Context, now time.Time, parent string, ts ...store.OAuthToken) error {
	p.hold()
	return p.Store.RotateOAuthTokens(ctx, now, parent, ts...)
}

// newOAuthClientOf sets up the server with the store and a client that
// alice let in, and returns a way to give her a new family of tokens.
func newOAuthClientOf(t *testing.T, st OAuthStore) (*Server, *mcpClient, func() tokens) {
	t.Helper()
	f := newFakeIdP(t)
	s, _ := newOIDCServer(t, f)
	s.SetOAuth(st, func(string) string { return "write" })
	s.api.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	c := &mcpClient{t: t, h: s.Handler(), f: f, redirect: "http://localhost:60123/callback"}
	w := c.do("POST", "/oauth/register", `{"redirect_uris":["http://localhost/callback"],"client_name":"x"}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &reg)
	c.clientID = reg.ClientID
	target, verifier := c.authorizeURL("", "s0", nil)
	alice, next := c.login("alice@example.com", target)
	code := c.codeOf(c.consent(c.do("GET", next, "", nil, alice), "allow", alice), "s0")
	first, status := c.exchange(code, verifier)
	if status != http.StatusOK {
		t.Fatalf("exchange: %d", status)
	}
	n := 0
	return s, c, func() tokens {
		if n++; n == 1 {
			return first
		}
		state := fmt.Sprintf("s%d", n)
		target, verifier := c.authorizeURL("", state, nil)
		tok, status := c.exchange(c.codeOf(c.do("GET", target, "", nil, alice), state), verifier) // consented: no page
		if status != http.StatusOK {
			t.Fatalf("exchange: %d", status)
		}
		return tok
	}
}

// A refresh under way when its family is taken back, by another use of its
// refresh token (stolen: reuse detection) or by a revocation, gives no
// tokens: none of the family outlives it (audit run-2).
func TestOAuthRefreshTakenBackUnderWay(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := &pausingStore{Store: st}
	_, c, family := newOAuthClientOf(t, p)

	for _, takeBack := range []struct {
		name string
		do   func(tok tokens)
	}{
		{"reuse", func(tok tokens) {
			if _, status := c.refresh(tok.Refresh); status != http.StatusBadRequest {
				t.Errorf("reuse: %d", status)
			}
		}},
		{"revocation", func(tok tokens) {
			if w := c.form("/oauth/revoke", map[string][]string{"token": {tok.Access}}); w.Code != http.StatusOK {
				t.Errorf("revoke: %d", w.Code)
			}
		}},
	} {
		tok := family()
		p.held, p.release = make(chan struct{}), make(chan struct{})
		held := p.held
		type result struct {
			tok    tokens
			status int
		}
		done := make(chan result)
		go func() {
			tok, status := c.refresh(tok.Refresh)
			done <- result{tok, status}
		}()
		select { // the refresh used its token, and has not saved the new ones
		case <-held:
		case <-time.After(10 * time.Second):
			t.Fatal("the refresh did not come to the save of its tokens")
		}
		takeBack.do(tok)
		if w := c.mcp(tok.Access, listTools); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: the access token of the family: %d", takeBack.name, w.Code)
		}
		close(p.release)
		r := <-done
		if r.status != http.StatusBadRequest || r.tok.Error != "invalid_grant" || r.tok.Access != "" {
			t.Errorf("%s: the refresh under way: %d %+v", takeBack.name, r.status, r.tok)
		}
	}

	// A refresh with nothing in between still works.
	tok := family()
	next, status := c.refresh(tok.Refresh)
	if status != http.StatusOK {
		t.Fatalf("refresh: %d", status)
	}
	if w := c.mcp(next.Access, listTools); w.Code != http.StatusTeapot {
		t.Errorf("the refreshed token: %d", w.Code)
	}
}

// The registrations anyone may send cannot fill the room of the clients:
// a client no person let in is forgotten after clientUnletTTL, and requests
// refused do not use the room of the minute (audit run-2).
func TestOAuthRegistrationsCannotFillTheClients(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, c, family := newOAuthClientOf(t, st)
	tok := family()
	now := time.Now()
	s.oauth.now = func() time.Time { return now }

	register := func() int {
		return c.do("POST", "/oauth/register", `{"redirect_uris":["http://127.0.0.1/cb"],"client_name":"a"}`, nil).Code
	}
	// Refused requests do not use the minute.
	for range registrationsPerMinute + 5 {
		if code := c.do("POST", "/oauth/register", `not json`, nil).Code; code != http.StatusBadRequest {
			t.Fatalf("a body not JSON: %d", code)
		}
	}
	if code := register(); code != http.StatusCreated {
		t.Errorf("after refused requests: %d", code)
	}
	// Registering all the time at the most the minute allows, for longer
	// than it takes to fill maxClients if they were all kept.
	minutes := 2*maxClients/registrationsPerMinute + 1
	for m := range minutes {
		now = now.Add(time.Minute)
		for i := range registrationsPerMinute {
			if code := register(); code != http.StatusCreated {
				t.Fatalf("minute %d, registration %d: %d", m, i, code)
			}
		}
	}
	// The client alice let in is kept, and its tokens work.
	now = now.Add(time.Minute)
	if next, status := c.refresh(tok.Refresh); status != http.StatusOK {
		t.Errorf("refresh of the client let in: %d", status)
	} else if w := c.mcp(next.Access, listTools); w.Code != http.StatusTeapot {
		t.Errorf("the client let in: %d", w.Code)
	}
}
