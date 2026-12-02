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
	if _, _, ok, _ := st.OAuthConsent(context.Background(), "alice@example.com", c.clientID); ok {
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
	want := "socket person:alice@example.com 200|socket family:" + familyOf(a.Refresh)[:8] + "… 200|socket  400"
	if strings.Join(got, "|") != want {
		t.Errorf("records:\n got %s\nwant %s", strings.Join(got, "|"), want)
	}
}

// The tokens of a person taken out of server.users go at their first use
// and at the start of the daemon, and do not come back when the person is
// put back; acron oauth rm takes the codes not exchanged too.
func TestOAuthTakenBackForGood(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, c, family := newOAuthClientOf(t, st)
	roleOf := s.roleOf
	out := func(email string) string {
		if email == "alice@example.com" {
			return ""
		}
		return roleOf(email)
	}

	a := family()
	s.SetRoles(out)
	if w := c.mcp(a.Access, listTools); w.Code != http.StatusForbidden {
		t.Errorf("out of server.users: %d", w.Code)
	}
	s.SetRoles(roleOf)
	if w := c.mcp(a.Access, listTools); w.Code != http.StatusUnauthorized {
		t.Errorf("put back, the token used while out: %d", w.Code)
	}

	b := family()
	s.SetRoles(out) // the daemon starts without her
	if n, err := s.PruneOAuthPeople(context.Background()); err != nil || n != 1 {
		t.Errorf("prune: %d %v", n, err)
	}
	s.SetRoles(roleOf)
	if n, _ := s.PruneOAuthPeople(context.Background()); n != 0 {
		t.Errorf("prune of the people in server.users: %d", n)
	}
	if w := c.mcp(b.Access, listTools); w.Code != http.StatusUnauthorized {
		t.Errorf("put back, a token of the time out: %d", w.Code)
	}

	// A code given just before acron oauth rm gives no tokens (the prune
	// took the consent: the page asks again).
	target, verifier := c.authorizeURL("", "z", nil)
	alice, next := c.login("alice@example.com", target)
	code := c.codeOf(c.consent(c.do("GET", next, "", nil, alice), "allow", alice), "z")
	w := httptest.NewRecorder()
	s.LocalHandler().ServeHTTP(w, httptest.NewRequest("DELETE", "/local/oauth?email=alice@example.com", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("rm: %d %s", w.Code, w.Body)
	}
	if _, status := c.exchange(code, verifier); status != http.StatusBadRequest {
		t.Errorf("a code given before rm: %d", status)
	}
}

// A remembered consent gives a code with no page, and the record tells it;
// one person holds maxAuthCodesPerPerson codes not exchanged at most, and
// the others still get theirs.
func TestOAuthCodesOfAPerson(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, c, _ := newOAuthClientOf(t, st) // alice consented
	s.SetAudit(st)
	target, _ := c.authorizeURL("", "a", nil)
	alice, next := c.login("alice@example.com", target)
	for i := range maxAuthCodesPerPerson + 3 {
		w := c.do("GET", next, "", nil, alice)
		switch {
		case i < maxAuthCodesPerPerson && w.Code != http.StatusFound:
			t.Fatalf("code %d: %d", i, w.Code)
		case i >= maxAuthCodesPerPerson && w.Code != http.StatusServiceUnavailable:
			t.Errorf("code %d past the bound: %d", i, w.Code)
		}
	}
	target, _ = c.authorizeURL("", "b", nil)
	bob, next := c.login("bob@example.com", target)
	if code := c.codeOf(c.consent(c.do("GET", next, "", nil, bob), "allow", bob), "b"); code == "" {
		t.Error("another person gets no code")
	}

	es, err := st.Audit(context.Background(), "", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	reuse := 0
	for _, e := range es {
		if e.Action == "grant_mcp_reuse" {
			if e.Name != "alice@example.com" || e.Target != "client:"+c.clientID || e.Status != http.StatusOK {
				t.Errorf("record: %+v", e)
			}
			reuse++
		}
	}
	if reuse != maxAuthCodesPerPerson {
		t.Errorf("records of the codes given by a remembered consent: %d", reuse)
	}
}
