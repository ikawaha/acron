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

// PruneOAuthClients forgets, with their consents and tokens, the clients not used
// since before, and the clients registered before unusedBefore that no
// person let in (no consent, and never given a token): anyone may register,
// so these must not hold the room of the clients people use for long. It
// returns how many clients are left.
func (s *Store) PruneOAuthClients(ctx context.Context, before, unusedBefore time.Time) (int, error) {
	const stale = `last_used_at < ? OR (created_at < ? AND last_used_at = created_at
		AND NOT EXISTS (SELECT 1 FROM oauth_consents WHERE oauth_consents.client_id = oauth_clients.id))`
	for _, table := range []string{"oauth_consents", "oauth_tokens"} {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE client_id IN (SELECT id FROM oauth_clients WHERE `+stale+`)`, before.Unix(), unusedBefore.Unix()); err != nil {
			return 0, err
		}
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM oauth_clients WHERE `+stale, before.Unix(), unusedBefore.Unix()); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM oauth_clients`).Scan(&n)
	return n, err
}

// OAuthConsent returns the scope a person consented to give the client, and
// when they last did; ok false when they did not.
func (s *Store) OAuthConsent(ctx context.Context, email, clientID string) (string, time.Time, bool, error) {
	var scope string
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT scope, created_at FROM oauth_consents WHERE email = ? AND client_id = ?`, email, clientID).Scan(&scope, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	return scope, time.Unix(at, 0), err == nil, err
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
	Hash     string
	Kind     string
	Family   string
	Email    string
	ClientID string
	Scope    string
	// Resource is what the token is for: OAuthMCP (the MCP), or OAuthAPI
	// (the REST API).
	Resource  string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// What the tokens are for.
const (
	OAuthMCP = "mcp"
	OAuthAPI = "api"
)

// CreateOAuthTokens saves the tokens of a new authorization (a new family),
// and forgets the tokens that expired. A person keeps maxFamilies families
// at most: the families refreshed the longest ago go first, so that the
// authorizations of one person cannot grow the store without end.
func (s *Store) CreateOAuthTokens(ctx context.Context, now time.Time, maxFamilies int, ts ...OAuthToken) error {
	return s.saveOAuthTokens(ctx, now, "", maxFamilies, ts)
}

// RotateOAuthTokens saves the tokens given for the refresh token of parent,
// which UseOAuthRefreshToken marked used, in place of all the tokens of the
// family: a family holds one access token and one refresh token, however
// often it is refreshed. A refresh token sent again after that is told by
// the family its value names (UseOAuthRefreshToken). It saves them only if
// parent is still kept: a reuse or a revocation of its family since then
// took parent back with the family, and then nothing is saved
// (ErrOAuthTokenReused), so that the tokens of a refresh under way do not
// outlive their family.
func (s *Store) RotateOAuthTokens(ctx context.Context, now time.Time, parent string, ts ...OAuthToken) error {
	return s.saveOAuthTokens(ctx, now, parent, 0, ts)
}

func (s *Store) saveOAuthTokens(ctx context.Context, now time.Time, parent string, maxFamilies int, ts []OAuthToken) error {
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
		for _, t := range ts {
			if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE family = ?`, t.Family); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE expires_at <= ?`, now.Unix()); err != nil {
		return err
	}
	for _, t := range ts {
		resource := t.Resource
		if resource == "" {
			resource = OAuthMCP
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_tokens (hash, kind, family, email, client_id, scope, created_at, expires_at, resource) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			t.Hash, t.Kind, t.Family, t.Email, t.ClientID, t.Scope, t.CreatedAt.Unix(), t.ExpiresAt.Unix(), resource); err != nil {
			return err
		}
	}
	if parent == "" && maxFamilies > 0 {
		for _, email := range uniqueEmails(ts) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE family IN (
				SELECT family FROM oauth_tokens WHERE email = ? GROUP BY family ORDER BY MAX(created_at) DESC, MAX(rowid) DESC LIMIT -1 OFFSET ?)`, email, maxFamilies); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func uniqueEmails(ts []OAuthToken) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range ts {
		if !seen[t.Email] {
			seen[t.Email] = true
			out = append(out, t.Email)
		}
	}
	return out
}

func scanOAuthToken(row interface{ Scan(...any) error }) (OAuthToken, bool, error) {
	var t OAuthToken
	var created, exp, used int64
	err := row.Scan(&t.Hash, &t.Kind, &t.Family, &t.Email, &t.ClientID, &t.Scope, &created, &exp, &used, &t.Resource)
	t.CreatedAt, t.ExpiresAt = time.Unix(created, 0), time.Unix(exp, 0)
	return t, used != 0, err
}

const oauthTokenColumns = `hash, kind, family, email, client_id, scope, created_at, expires_at, used, resource`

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
// its family (ErrOAuthTokenReused): one still kept and marked used, or one
// that is gone but names a family still kept (family, from the value of
// the token; RotateOAuthTokens forgets the tokens it replaces). ok false
// when there is none, or it expired.
func (s *Store) UseOAuthRefreshToken(ctx context.Context, hash, family string, now time.Time) (OAuthToken, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return OAuthToken{}, false, err
	}
	defer tx.Rollback()
	t, used, err := scanOAuthToken(tx.QueryRowContext(ctx, `SELECT `+oauthTokenColumns+` FROM oauth_tokens WHERE hash = ? AND kind = ?`, hash, OAuthRefresh))
	if errors.Is(err, sql.ErrNoRows) {
		if family == "" {
			return OAuthToken{}, false, nil
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE family = ?`, family)
		if err != nil {
			return OAuthToken{}, false, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return OAuthToken{}, false, nil
		}
		if err := tx.Commit(); err != nil {
			return OAuthToken{}, false, err
		}
		return OAuthToken{}, false, ErrOAuthTokenReused
	}
	if err != nil {
		return OAuthToken{}, false, err
	}
	if family != "" && family != t.Family {
		return OAuthToken{}, false, nil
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
// tokens of the same authorization). With clientID, only a token given to
// that client is taken back (RFC 7009 2.1).
func (s *Store) RevokeOAuthToken(ctx context.Context, hash, clientID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE family IN (
		SELECT family FROM oauth_tokens WHERE hash = ? AND (? = '' OR client_id = ?))`, hash, clientID, clientID)
	return err
}

// OAuthFamily is the tokens of one authorization of a person to a client,
// as long as one of them is not expired.
type OAuthFamily struct {
	Family      string
	Email       string
	ClientID    string
	ClientName  string // "" when the client is gone
	Scope       string
	Resource    string    // OAuthMCP or OAuthAPI
	RefreshedAt time.Time // when its latest tokens were given
	ExpiresAt   time.Time // when its refresh token expires
}

// OAuthFamilies lists the families of tokens not expired at now, by person
// and the latest first.
func (s *Store) OAuthFamilies(ctx context.Context, now time.Time) ([]OAuthFamily, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.family, t.email, t.client_id, COALESCE(c.name, ''),
		MAX(CASE WHEN t.created_at = (SELECT MAX(created_at) FROM oauth_tokens WHERE family = t.family) THEN t.scope END),
		MAX(t.resource), MAX(t.created_at), MAX(CASE WHEN t.kind = ? THEN t.expires_at ELSE 0 END)
		FROM oauth_tokens t LEFT JOIN oauth_clients c ON c.id = t.client_id
		WHERE t.expires_at > ? GROUP BY t.family ORDER BY t.email, MAX(t.created_at) DESC, MAX(t.rowid) DESC`, OAuthRefresh, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OAuthFamily
	for rows.Next() {
		var f OAuthFamily
		var scope sql.NullString
		var refreshed, exp int64
		if err := rows.Scan(&f.Family, &f.Email, &f.ClientID, &f.ClientName, &scope, &f.Resource, &refreshed, &exp); err != nil {
			return nil, err
		}
		f.Scope, f.RefreshedAt = scope.String, time.Unix(refreshed, 0)
		if exp > 0 {
			f.ExpiresAt = time.Unix(exp, 0)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// RevokeOAuth takes back the families of tokens of a person (email), of a
// client (clientID) or one family, those given all matching; with email or
// clientID and no family, the consents matching too, so that the client
// asks the person again. It returns how many families it took back.
func (s *Store) RevokeOAuth(ctx context.Context, email, clientID, family string) (int, error) {
	if email == "" && clientID == "" && family == "" {
		return 0, errors.New("give a person, a client or a family")
	}
	const match = `(? = '' OR email = ?) AND (? = '' OR client_id = ?)`
	args := []any{email, email, clientID, clientID}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT family) FROM oauth_tokens WHERE `+match+` AND (? = '' OR family = ?)`,
		append(args, family, family)...).Scan(&n); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE `+match+` AND (? = '' OR family = ?)`, append(args, family, family)...); err != nil {
		return 0, err
	}
	if family == "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_consents WHERE `+match, args...); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}
