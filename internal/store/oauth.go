package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// acron is the authorization server of its MCP (OAuth 2.1): the clients
// that registered (Claude Code and the like), the consents of the people to
// them, and the tokens given. The store keeps the hash of each token; the
// client holds the value.

// OAuthClient is a client that registered (dynamic client registration).
type OAuthClient struct {
	ID           string
	Name         string
	RedirectURIs []string
	CreatedAt    time.Time
	LastUsedAt   time.Time
}

// CreateOAuthClient saves a client.
func (s *Store) CreateOAuthClient(ctx context.Context, c OAuthClient) error {
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO oauth_clients (id, name, redirect_uris, created_at, last_used_at) VALUES (?, ?, ?, ?, ?)`,
		c.ID, c.Name, string(uris), c.CreatedAt.Unix(), c.LastUsedAt.Unix())
	return err
}

// OAuthClientByID returns the client of id; ok false when there is none.
func (s *Store) OAuthClientByID(ctx context.Context, id string) (OAuthClient, bool, error) {
	var c OAuthClient
	var uris string
	var created, used int64
	err := s.db.QueryRowContext(ctx, `SELECT id, name, redirect_uris, created_at, last_used_at FROM oauth_clients WHERE id = ?`, id).
		Scan(&c.ID, &c.Name, &uris, &created, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	if err := json.Unmarshal([]byte(uris), &c.RedirectURIs); err != nil {
		return c, false, err
	}
	c.CreatedAt, c.LastUsedAt = time.Unix(created, 0), time.Unix(used, 0)
	return c, true, nil
}

// TouchOAuthClient notes that the client was used at now.
func (s *Store) TouchOAuthClient(ctx context.Context, id string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE oauth_clients SET last_used_at = ? WHERE id = ?`, now.Unix(), id)
	return err
}

// PruneOAuthClients forgets, with their consents, the clients not used
// since before, and the clients registered before unusedBefore that no
// person let in (no consent, and never given a token): anyone may register,
// so these must not hold the room of the clients people use for long. It
// returns how many clients are left.
func (s *Store) PruneOAuthClients(ctx context.Context, before, unusedBefore time.Time) (int, error) {
	const stale = `last_used_at < ? OR (created_at < ? AND last_used_at = created_at
		AND NOT EXISTS (SELECT 1 FROM oauth_consents WHERE oauth_consents.client_id = oauth_clients.id))`
	if _, err := s.db.ExecContext(ctx, `DELETE FROM oauth_consents WHERE client_id IN (SELECT id FROM oauth_clients WHERE `+stale+`)`, before.Unix(), unusedBefore.Unix()); err != nil {
		return 0, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM oauth_clients WHERE `+stale, before.Unix(), unusedBefore.Unix()); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM oauth_clients`).Scan(&n)
	return n, err
}

// OAuthConsent returns the scope a person consented to give the client;
// ok false when they did not.
func (s *Store) OAuthConsent(ctx context.Context, email, clientID string) (string, bool, error) {
	var scope string
	err := s.db.QueryRowContext(ctx, `SELECT scope FROM oauth_consents WHERE email = ? AND client_id = ?`, email, clientID).Scan(&scope)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return scope, err == nil, err
}

// SaveOAuthConsent keeps that a person consented to give the client scope.
func (s *Store) SaveOAuthConsent(ctx context.Context, email, clientID, scope string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO oauth_consents (email, client_id, scope, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (email, client_id) DO UPDATE SET scope = excluded.scope, created_at = excluded.created_at`, email, clientID, scope, now.Unix())
	return err
}

// Kinds of OAuth tokens.
const (
	OAuthAccess  = "access"
	OAuthRefresh = "refresh"
)

// OAuthToken is a token given to a client for a person. Family is shared by
// the tokens that came from one authorization, refreshed one after another.
type OAuthToken struct {
	Hash      string
	Kind      string
	Family    string
	Email     string
	ClientID  string
	Scope     string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// CreateOAuthTokens saves the tokens of a new authorization, and forgets
// the tokens that expired.
func (s *Store) CreateOAuthTokens(ctx context.Context, now time.Time, ts ...OAuthToken) error {
	return s.saveOAuthTokens(ctx, now, "", ts)
}

// RotateOAuthTokens saves the tokens given for the refresh token of parent,
// which UseOAuthRefreshToken marked used, only if parent is still kept: a
// reuse or a revocation of its family since then took parent back with the
// family, and then nothing is saved (ErrOAuthTokenReused), so that the
// tokens of a refresh under way do not outlive their family.
func (s *Store) RotateOAuthTokens(ctx context.Context, now time.Time, parent string, ts ...OAuthToken) error {
	return s.saveOAuthTokens(ctx, now, parent, ts)
}

func (s *Store) saveOAuthTokens(ctx context.Context, now time.Time, parent string, ts []OAuthToken) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if parent != "" {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM oauth_tokens WHERE hash = ? AND kind = ? AND used = 1`, parent, OAuthRefresh).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrOAuthTokenReused
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE expires_at <= ?`, now.Unix()); err != nil {
		return err
	}
	for _, t := range ts {
		if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_tokens (hash, kind, family, email, client_id, scope, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			t.Hash, t.Kind, t.Family, t.Email, t.ClientID, t.Scope, t.CreatedAt.Unix(), t.ExpiresAt.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func scanOAuthToken(row interface{ Scan(...any) error }) (OAuthToken, bool, error) {
	var t OAuthToken
	var created, exp, used int64
	err := row.Scan(&t.Hash, &t.Kind, &t.Family, &t.Email, &t.ClientID, &t.Scope, &created, &exp, &used)
	t.CreatedAt, t.ExpiresAt = time.Unix(created, 0), time.Unix(exp, 0)
	return t, used != 0, err
}

const oauthTokenColumns = `hash, kind, family, email, client_id, scope, created_at, expires_at, used`

// OAuthAccessToken returns the access token of hash that is not expired at
// now; ok false when there is none.
func (s *Store) OAuthAccessToken(ctx context.Context, hash string, now time.Time) (OAuthToken, bool, error) {
	t, _, err := scanOAuthToken(s.db.QueryRowContext(ctx, `SELECT `+oauthTokenColumns+` FROM oauth_tokens WHERE hash = ? AND kind = ? AND expires_at > ?`,
		hash, OAuthAccess, now.Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthToken{}, false, nil
	}
	return t, err == nil, err
}

// ErrOAuthTokenReused is a refresh token sent again after it was used: one
// of the two who sent it stole it, so the whole family is taken back.
var ErrOAuthTokenReused = errors.New("the refresh token was used already")

// UseOAuthRefreshToken takes the refresh token of hash for one use, at now:
// it returns the token, and marks it used. A token used before takes back
// its family (ErrOAuthTokenReused); ok false when there is none, or it
// expired.
func (s *Store) UseOAuthRefreshToken(ctx context.Context, hash string, now time.Time) (OAuthToken, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return OAuthToken{}, false, err
	}
	defer tx.Rollback()
	t, used, err := scanOAuthToken(tx.QueryRowContext(ctx, `SELECT `+oauthTokenColumns+` FROM oauth_tokens WHERE hash = ? AND kind = ?`, hash, OAuthRefresh))
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthToken{}, false, nil
	}
	if err != nil {
		return OAuthToken{}, false, err
	}
	if used {
		if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE family = ?`, t.Family); err != nil {
			return OAuthToken{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return OAuthToken{}, false, err
		}
		return OAuthToken{}, false, ErrOAuthTokenReused
	}
	if !now.Before(t.ExpiresAt) {
		return OAuthToken{}, false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE oauth_tokens SET used = 1 WHERE hash = ?`, hash); err != nil {
		return OAuthToken{}, false, err
	}
	return t, true, tx.Commit()
}

// RevokeOAuthToken takes back the token of hash with its family (the
// tokens of the same authorization).
func (s *Store) RevokeOAuthToken(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE family IN (SELECT family FROM oauth_tokens WHERE hash = ?)`, hash)
	return err
}
