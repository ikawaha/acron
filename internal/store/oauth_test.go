package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOAuthStore(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().Truncate(time.Second)

	// Clients: saved, found, pruned when unused.
	c := OAuthClient{ID: "c1", Name: "Claude Code", RedirectURIs: []string{"http://localhost/callback"}, CreatedAt: now, LastUsedAt: now}
	if err := st.CreateOAuthClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	old := OAuthClient{ID: "c0", Name: "old", RedirectURIs: []string{"http://127.0.0.1/cb"}, CreatedAt: now.Add(-60 * 24 * time.Hour), LastUsedAt: now.Add(-60 * 24 * time.Hour)}
	st.CreateOAuthClient(ctx, old)
	if got, ok, err := st.OAuthClientByID(ctx, "c1"); err != nil || !ok || got.Name != "Claude Code" || len(got.RedirectURIs) != 1 {
		t.Errorf("client: %+v %v %v", got, ok, err)
	}
	// Registered an hour ago: one no person let in, one with a consent, one
	// given a token.
	hour := now.Add(-time.Hour)
	for _, id := range []string{"unlet", "consented", "used"} {
		st.CreateOAuthClient(ctx, OAuthClient{ID: id, Name: id, RedirectURIs: []string{"http://localhost/cb"}, CreatedAt: hour, LastUsedAt: hour})
	}
	st.SaveOAuthConsent(ctx, "a@example.com", "consented", "acron:read", hour)
	st.TouchOAuthClient(ctx, "used", hour.Add(time.Minute))
	if n, err := st.PruneOAuthClients(ctx, now.Add(-30*24*time.Hour), now.Add(-30*time.Minute)); err != nil || n != 3 {
		t.Errorf("prune: %d %v", n, err)
	}
	if _, ok, _ := st.OAuthClientByID(ctx, "c0"); ok {
		t.Error("an unused client is kept")
	}
	if _, ok, _ := st.OAuthClientByID(ctx, "unlet"); ok {
		t.Error("a client no person let in is kept past its time")
	}
	for _, id := range []string{"c1", "consented", "used"} {
		if _, ok, _ := st.OAuthClientByID(ctx, id); !ok {
			t.Errorf("client %s was pruned", id)
		}
	}

	// Consents: kept per person and client, changed in place.
	if _, _, ok, _ := st.OAuthConsent(ctx, "a@example.com", "c1"); ok {
		t.Error("a consent before any")
	}
	st.SaveOAuthConsent(ctx, "a@example.com", "c1", "acron:read", now)
	st.SaveOAuthConsent(ctx, "a@example.com", "c1", "acron:write", now)
	if scope, _, ok, err := st.OAuthConsent(ctx, "a@example.com", "c1"); err != nil || !ok || scope != "acron:write" {
		t.Errorf("consent: %q %v %v", scope, ok, err)
	}

	// Tokens: an access token is found until it expires; a refresh token is
	// used once, and used again it takes back its family.
	tok := func(hash, kind, family string, exp time.Time) OAuthToken {
		return OAuthToken{Hash: hash, Kind: kind, Family: family, Email: "a@example.com", ClientID: "c1", Scope: "acron:read", CreatedAt: now, ExpiresAt: exp}
	}
	if err := st.CreateOAuthTokens(ctx, now, 0, tok("a1", OAuthAccess, "f", now.Add(time.Hour)), tok("r1", OAuthRefresh, "f", now.Add(24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := st.OAuthAccessToken(ctx, "a1", now); err != nil || !ok || got.Email != "a@example.com" || got.Family != "f" {
		t.Errorf("access: %+v %v %v", got, ok, err)
	}
	if _, ok, _ := st.OAuthAccessToken(ctx, "a1", now.Add(time.Hour)); ok {
		t.Error("an expired access token is taken")
	}
	if _, ok, _ := st.OAuthAccessToken(ctx, "r1", now); ok {
		t.Error("a refresh token is taken as an access token")
	}
	if got, ok, err := st.UseOAuthRefreshToken(ctx, "r1", "f", now); err != nil || !ok || got.Family != "f" {
		t.Errorf("refresh: %+v %v %v", got, ok, err)
	}
	if err := st.RotateOAuthTokens(ctx, now, "r1", tok("a2", OAuthAccess, "f", now.Add(time.Hour)), tok("r2", OAuthRefresh, "f", now.Add(24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	// The rotation forgets the tokens it replaces: a family holds one pair.
	if _, ok, _ := st.OAuthAccessToken(ctx, "a1", now); ok {
		t.Error("the access token replaced by a refresh is taken")
	}
	if n := countTokens(t, st, "f"); n != 2 {
		t.Errorf("tokens of the family after a refresh: %d", n)
	}
	// r1 is gone, but names its family: sent again, it is a reuse.
	if _, ok, err := st.UseOAuthRefreshToken(ctx, "r1", "", now); err != nil || ok {
		t.Errorf("a token gone naming no family: %v %v", ok, err)
	}
	if _, ok, err := st.UseOAuthRefreshToken(ctx, "r2", "other", now); err != nil || ok {
		t.Errorf("a token naming another family than its own: %v %v", ok, err)
	}
	if _, _, err := st.UseOAuthRefreshToken(ctx, "r1", "f", now); !errors.Is(err, ErrOAuthTokenReused) {
		t.Errorf("reuse: %v", err)
	}
	for _, h := range []string{"a2"} {
		if _, ok, _ := st.OAuthAccessToken(ctx, h, now); ok {
			t.Errorf("%s survived the reuse of its family", h)
		}
	}
	if _, ok, _ := st.UseOAuthRefreshToken(ctx, "r2", "f", now); ok {
		t.Error("r2 survived the reuse of its family")
	}
	// A refresh under way when its family is taken back saves nothing: the
	// tokens of the refresh do not outlive the family.
	st.CreateOAuthTokens(ctx, now, 0, tok("r5", OAuthRefresh, "k", now.Add(24*time.Hour)))
	if _, ok, err := st.UseOAuthRefreshToken(ctx, "r5", "k", now); err != nil || !ok {
		t.Fatalf("refresh r5: %v %v", ok, err)
	}
	if _, _, err := st.UseOAuthRefreshToken(ctx, "r5", "k", now); !errors.Is(err, ErrOAuthTokenReused) {
		t.Errorf("reuse of r5: %v", err)
	}
	if err := st.RotateOAuthTokens(ctx, now, "r5", tok("a6", OAuthAccess, "k", now.Add(time.Hour))); !errors.Is(err, ErrOAuthTokenReused) {
		t.Errorf("rotation after the reuse: %v", err)
	}
	if _, ok, _ := st.OAuthAccessToken(ctx, "a6", now); ok {
		t.Error("a token of a refresh outlived the reuse of its family")
	}
	st.CreateOAuthTokens(ctx, now, 0, tok("a7", OAuthAccess, "m", now.Add(time.Hour)), tok("r7", OAuthRefresh, "m", now.Add(24*time.Hour)))
	st.UseOAuthRefreshToken(ctx, "r7", "m", now)
	st.RevokeOAuthToken(ctx, "a7", "")
	if err := st.RotateOAuthTokens(ctx, now, "r7", tok("a8", OAuthAccess, "m", now.Add(time.Hour))); !errors.Is(err, ErrOAuthTokenReused) {
		t.Errorf("rotation after the revocation: %v", err)
	}
	// Revoking a token takes back its family; an expired refresh token is no use.
	st.CreateOAuthTokens(ctx, now, 0, tok("a3", OAuthAccess, "g", now.Add(time.Hour)), tok("r3", OAuthRefresh, "g", now.Add(time.Hour)))
	st.RevokeOAuthToken(ctx, "r3", "")
	if _, ok, _ := st.OAuthAccessToken(ctx, "a3", now); ok {
		t.Error("a3 survived the revocation of its family")
	}
	st.CreateOAuthTokens(ctx, now, 0, tok("r4", OAuthRefresh, "h", now.Add(time.Minute)))
	if _, ok, _ := st.UseOAuthRefreshToken(ctx, "r4", "h", now.Add(time.Hour)); ok {
		t.Error("an expired refresh token is taken")
	}
}

func countTokens(t *testing.T, st *Store, family string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM oauth_tokens WHERE family = ?`, family).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A person keeps maxFamilies families at most; families and consents are
// listed and taken back by person, client or family; a client whose tokens
// are forgotten when it is pruned.
func TestOAuthFamilies(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	st.CreateOAuthClient(ctx, OAuthClient{ID: "c1", Name: "Claude Code", RedirectURIs: []string{"http://localhost/cb"}, CreatedAt: now, LastUsedAt: now})
	st.CreateOAuthClient(ctx, OAuthClient{ID: "c2", Name: "other", RedirectURIs: []string{"http://localhost/cb"}, CreatedAt: now, LastUsedAt: now})
	pair := func(i int, email, client string, at time.Time) []OAuthToken {
		f := fmt.Sprintf("f%d", i)
		return []OAuthToken{
			{Hash: "a" + f, Kind: OAuthAccess, Family: f, Email: email, ClientID: client, Scope: "acron:read", CreatedAt: at, ExpiresAt: at.Add(time.Hour)},
			{Hash: "r" + f, Kind: OAuthRefresh, Family: f, Email: email, ClientID: client, Scope: "acron:read", CreatedAt: at, ExpiresAt: at.Add(24 * time.Hour)},
		}
	}
	for i := range 5 {
		if err := st.CreateOAuthTokens(ctx, now, 3, pair(i, "a@example.com", "c1", now.Add(time.Duration(i)*time.Second))...); err != nil {
			t.Fatal(err)
		}
	}
	st.CreateOAuthTokens(ctx, now, 3, pair(10, "b@example.com", "c1", now)...)
	st.CreateOAuthTokens(ctx, now, 3, pair(11, "b@example.com", "c2", now)...)
	fs, err := st.OAuthFamilies(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range fs {
		got = append(got, f.Email+"/"+f.Family+"/"+f.ClientName)
	}
	want := "a@example.com/f4/Claude Code a@example.com/f3/Claude Code a@example.com/f2/Claude Code b@example.com/f11/other b@example.com/f10/Claude Code"
	if strings.Join(got, " ") != want {
		t.Errorf("families:\n got %s\nwant %s", strings.Join(got, " "), want)
	}
	if fs[0].Scope != "acron:read" || !fs[0].ExpiresAt.Equal(now.Add(4*time.Second+24*time.Hour)) {
		t.Errorf("family: %+v", fs[0])
	}

	st.SaveOAuthConsent(ctx, "a@example.com", "c1", "acron:read", now)
	st.SaveOAuthConsent(ctx, "b@example.com", "c1", "acron:read", now)
	st.SaveOAuthConsent(ctx, "b@example.com", "c2", "acron:read", now)
	if _, err := st.RevokeOAuth(ctx, "", "", ""); err == nil {
		t.Error("a revocation of all")
	}
	if n, err := st.RevokeOAuth(ctx, "", "", "f3"); err != nil || n != 1 {
		t.Errorf("by family: %d %v", n, err)
	}
	if _, _, ok, _ := st.OAuthConsent(ctx, "a@example.com", "c1"); !ok {
		t.Error("the revocation of a family took the consent")
	}
	if n, err := st.RevokeOAuth(ctx, "b@example.com", "c2", ""); err != nil || n != 1 {
		t.Errorf("by person and client: %d %v", n, err)
	}
	if _, _, ok, _ := st.OAuthConsent(ctx, "b@example.com", "c2"); ok {
		t.Error("the consent of b to c2 is kept")
	}
	if _, _, ok, _ := st.OAuthConsent(ctx, "b@example.com", "c1"); !ok {
		t.Error("the consent of b to c1 was taken")
	}
	if n, err := st.RevokeOAuth(ctx, "a@example.com", "", ""); err != nil || n != 2 {
		t.Errorf("by person: %d %v", n, err)
	}
	if _, _, ok, _ := st.OAuthConsent(ctx, "a@example.com", "c1"); ok {
		t.Error("the consent of a is kept")
	}
	fs, _ = st.OAuthFamilies(ctx, now)
	if len(fs) != 1 || fs[0].Family != "f10" {
		t.Errorf("left: %+v", fs)
	}

	// Pruning a client forgets its tokens.
	if _, err := st.PruneOAuthClients(ctx, now.Add(time.Second), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if fs, _ := st.OAuthFamilies(ctx, now); len(fs) != 0 {
		t.Errorf("the tokens of a pruned client: %+v", fs)
	}
}
