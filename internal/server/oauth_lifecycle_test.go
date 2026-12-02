package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// A family holds one pair of tokens however often it is refreshed, and a
// refresh token it replaced is still known as reused; a person keeps
// maxFamiliesPerPerson families at most.
func TestOAuthTokensDoNotGrow(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	_, c, family := newOAuthClientOf(t, st)

	first := family()
	if familyOf(first.Refresh) == "" {
		t.Fatalf("the refresh token names no family: %q", first.Refresh)
	}
	tok := first
	for i := range 50 {
		next, status := c.refresh(tok.Refresh)
		if status != http.StatusOK {
			t.Fatalf("refresh %d: %d", i, status)
		}
		if w := c.mcp(tok.Access, listTools); w.Code != http.StatusUnauthorized {
			t.Fatalf("refresh %d: the access token it replaced: %d", i, w.Code)
		}
		tok = next
	}
	if w := c.mcp(tok.Access, listTools); w.Code != http.StatusTeapot {
		t.Errorf("the latest access token: %d", w.Code)
	}
	fs, _ := st.OAuthFamilies(context.Background(), time.Now())
	if len(fs) != 1 {
		t.Fatalf("families: %d", len(fs))
	}
	// The first refresh token, replaced 50 times ago, sent again takes the
	// family back.
	if _, status := c.refresh(first.Refresh); status != http.StatusBadRequest {
		t.Errorf("reuse of the first refresh token: %d", status)
	}
	if w := c.mcp(tok.Access, listTools); w.Code != http.StatusUnauthorized {
		t.Errorf("the family after the reuse: %d", w.Code)
	}

	// The families past the bound go, the one refreshed the longest ago
	// first.
	oldest := family()
	for range maxFamiliesPerPerson {
		family()
	}
	if _, status := c.refresh(oldest.Refresh); status != http.StatusBadRequest {
		t.Errorf("the family past the bound: %d", status)
	}
	if fs, _ := st.OAuthFamilies(context.Background(), time.Now()); len(fs) != maxFamiliesPerPerson {
		t.Errorf("families of alice: %d", len(fs))
	}
}

// A client takes back only its tokens at /oauth/revoke.
func TestOAuthRevokeByTheClient(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	_, c, family := newOAuthClientOf(t, st)
	tok := family()
	revoke := func(clientID string) {
		v := url.Values{"token": {tok.Access}}
		if clientID != "" {
			v.Set("client_id", clientID)
		}
		if w := c.form("/oauth/revoke", v); w.Code != http.StatusOK {
			t.Fatalf("revoke: %d", w.Code)
		}
	}
	revoke("acron_client_other")
	if w := c.mcp(tok.Access, listTools); w.Code != http.StatusTeapot {
		t.Errorf("taken back by another client: %d", w.Code)
	}
	revoke(c.clientID)
	if w := c.mcp(tok.Access, listTools); w.Code != http.StatusUnauthorized {
		t.Errorf("not taken back by its client: %d", w.Code)
	}
}

// The socket lists the families of tokens and takes them back by person,
// client or family, with the consents, and records it.
func TestOAuthTokensOnTheSocket(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, c, family := newOAuthClientOf(t, st)
	s.SetAudit(st)
	a, b := family(), family()
	local := s.LocalHandler()
	call := func(method, target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		local.ServeHTTP(w, httptest.NewRequest(method, target, nil))
		return w
	}

	w := call("GET", "/local/oauth")
	var list struct {
		Families []struct {
			Family     string `json:"family"`
			Email      string `json:"email"`
			ClientID   string `json:"client_id"`
			ClientName string `json:"client_name"`
			Scope      string `json:"scope"`
		} `json:"families"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK || len(list.Families) != 2 {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	if f := list.Families[0]; f.Family != familyOf(b.Refresh) || f.Email != "alice@example.com" || f.ClientID != c.clientID || f.ClientName != "x" || f.Scope != scopeRead {
		t.Errorf("the latest family: %+v", f)
	}
	if body := w.Body.String(); strings.Contains(body, a.Access) || strings.Contains(body, b.Refresh) {
		t.Error("the list shows a token")
	}

	if w := call("DELETE", "/local/oauth"); w.Code != http.StatusBadRequest {
		t.Errorf("a revocation of all: %d", w.Code)
	}
	if w := call("DELETE", "/local/oauth?family="+familyOf(a.Refresh)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"families":1`) {
		t.Errorf("by family: %d %s", w.Code, w.Body)
	}
	if w := c.mcp(a.Access, listTools); w.Code != http.StatusUnauthorized {
		t.Errorf("the family taken back: %d", w.Code)
	}
	if w := c.mcp(b.Access, listTools); w.Code != http.StatusTeapot {
		t.Errorf("the other family: %d", w.Code)
	}
	if w := call("DELETE", "/local/oauth?email=Alice@example.com"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"families":1`) {
		t.Errorf("by person: %d %s", w.Code, w.Body)
	}
	if w := c.mcp(b.Access, listTools); w.Code != http.StatusUnauthorized {
		t.Errorf("the families of the person taken back: %d", w.Code)
	}
	if _, ok, _ := st.OAuthConsent(context.Background(), "alice@example.com", c.clientID); ok {
		t.Error("the consent of the person is kept")
	}

	es, err := st.Audit(context.Background(), "", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range es {
		if e.Action == "revoke_mcp" {
			got = append(got, e.Kind+" "+e.Target+" "+itoa(e.Status))
		}
	}
	want := "socket person:alice@example.com 200|socket family:" + familyOf(a.Refresh) + " 200|socket  400"
	if strings.Join(got, "|") != want {
		t.Errorf("records:\n got %s\nwant %s", strings.Join(got, "|"), want)
	}
}
