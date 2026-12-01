package store

import (
	"context"
	"errors"
	"path/filepath"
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
	if _, ok, _ := st.OAuthConsent(ctx, "a@example.com", "c1"); ok {
		t.Error("a consent before any")
	}
	st.SaveOAuthConsent(ctx, "a@example.com", "c1", "acron:read", now)
	st.SaveOAuthConsent(ctx, "a@example.com", "c1", "acron:write", now)
	if scope, ok, err := st.OAuthConsent(ctx, "a@example.com", "c1"); err != nil || !ok || scope != "acron:write" {
		t.Errorf("consent: %q %v %v", scope, ok, err)
	}

	// Tokens: an access token is found until it expires; a refresh token is
	// used once, and used again it takes back its family.
	tok := func(hash, kind, family string, exp time.Time) OAuthToken {
		return OAuthToken{Hash: hash, Kind: kind, Family: family, Email: "a@example.com", ClientID: "c1", Scope: "acron:read", CreatedAt: now, ExpiresAt: exp}
	}
	if err := st.CreateOAuthTokens(ctx, now, tok("a1", OAuthAccess, "f", now.Add(time.Hour)), tok("r1", OAuthRefresh, "f", now.Add(24*time.Hour))); err != nil {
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
	if got, ok, err := st.UseOAuthRefreshToken(ctx, "r1", now); err != nil || !ok || got.Family != "f" {
		t.Errorf("refresh: %+v %v %v", got, ok, err)
	}
	if err := st.RotateOAuthTokens(ctx, now, "r1", tok("a2", OAuthAccess, "f", now.Add(time.Hour)), tok("r2", OAuthRefresh, "f", now.Add(24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.UseOAuthRefreshToken(ctx, "r1", now); !errors.Is(err, ErrOAuthTokenReused) {
		t.Errorf("reuse: %v", err)
	}
	for _, h := range []string{"a2"} {
		if _, ok, _ := st.OAuthAccessToken(ctx, h, now); ok {
			t.Errorf("%s survived the reuse of its family", h)
		}
	}
	if _, ok, _ := st.UseOAuthRefreshToken(ctx, "r2", now); ok {
		t.Error("r2 survived the reuse of its family")
	}
	// A refresh under way when its family is taken back saves nothing: the
	// tokens of the refresh do not outlive the family.
	st.CreateOAuthTokens(ctx, now, tok("r5", OAuthRefresh, "k", now.Add(24*time.Hour)))
	if _, ok, err := st.UseOAuthRefreshToken(ctx, "r5", now); err != nil || !ok {
		t.Fatalf("refresh r5: %v %v", ok, err)
	}
	if _, _, err := st.UseOAuthRefreshToken(ctx, "r5", now); !errors.Is(err, ErrOAuthTokenReused) {
		t.Errorf("reuse of r5: %v", err)
	}
	if err := st.RotateOAuthTokens(ctx, now, "r5", tok("a6", OAuthAccess, "k", now.Add(time.Hour))); !errors.Is(err, ErrOAuthTokenReused) {
		t.Errorf("rotation after the reuse: %v", err)
	}
	if _, ok, _ := st.OAuthAccessToken(ctx, "a6", now); ok {
		t.Error("a token of a refresh outlived the reuse of its family")
	}
	st.CreateOAuthTokens(ctx, now, tok("a7", OAuthAccess, "m", now.Add(time.Hour)), tok("r7", OAuthRefresh, "m", now.Add(24*time.Hour)))
	st.UseOAuthRefreshToken(ctx, "r7", now)
	st.RevokeOAuthToken(ctx, "a7")
	if err := st.RotateOAuthTokens(ctx, now, "r7", tok("a8", OAuthAccess, "m", now.Add(time.Hour))); !errors.Is(err, ErrOAuthTokenReused) {
		t.Errorf("rotation after the revocation: %v", err)
	}
	// Revoking a token takes back its family; an expired refresh token is no use.
	st.CreateOAuthTokens(ctx, now, tok("a3", OAuthAccess, "g", now.Add(time.Hour)), tok("r3", OAuthRefresh, "g", now.Add(time.Hour)))
	st.RevokeOAuthToken(ctx, "r3")
	if _, ok, _ := st.OAuthAccessToken(ctx, "a3", now); ok {
		t.Error("a3 survived the revocation of its family")
	}
	st.CreateOAuthTokens(ctx, now, tok("r4", OAuthRefresh, "h", now.Add(time.Minute)))
	if _, ok, _ := st.UseOAuthRefreshToken(ctx, "r4", now.Add(time.Hour)); ok {
		t.Error("an expired refresh token is taken")
	}
}
