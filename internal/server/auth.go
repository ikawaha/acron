package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// The kinds of the identities of the requests on the TCP address.
const (
	KindKey     = "key"     // an API key
	KindSession = "session" // a login of the dashboard (acron ui)
	KindUser    = "user"    // a person the load balancer logged in (server mode)
	KindOAuth   = "oauth"   // a person, through an MCP client with an OAuth token of acron
)

// Identity is who sent a request on the TCP address, and its role
// (store.RoleRead or store.RoleWrite).
type Identity struct {
	Kind string
	Name string
	Role string
	// Session is a person logged in with a session of acron (the OIDC
	// provider), who logs out at acron, not at the load balancer.
	Session bool
	// Limited is an OAuth token of a person who could change over MCP
	// with a wider scope: a refusal tells the client to ask for it.
	Limited bool
}

type identityKey struct{}

// WithIdentity is ctx with the identity of its request.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// IdentityFrom is the identity of the request of ctx; the zero Identity for
// a request on the socket.
func IdentityFrom(ctx context.Context) Identity {
	id, _ := ctx.Value(identityKey{}).(Identity)
	return id
}

// APIKeys keeps the API keys of the clients, by the hash of their value.
type APIKeys interface {
	APIKeyRole(ctx context.Context, hash string, now time.Time) (name, role string, ok bool, err error)
	CreateAPIKey(ctx context.Context, name, role, hash string, now time.Time) error
	APIKeys(ctx context.Context) ([]store.APIKey, error)
	DeleteAPIKey(ctx context.Context, name string) (bool, error)
}

// guardConfig is what guard checks the requests of the TCP address against.
type guardConfig struct {
	// token is the token of the data directory, which the TCP address
	// refuses: it is for the socket.
	token string
	addr  string
	// session gives whose the session of the request is: "" for a login of
	// acron ui, or the e-mail address of a person of the OIDC provider.
	session func(http.ResponseWriter, *http.Request) (email string, ok bool)
	keys    APIKeys // nil for none
	// The host and the origin of the server mode; empty for none.
	publicHost, publicOrigin string
	// alb checks who the people are, and roleOf gives their role ("" for
	// none); nil for no load balancer.
	alb    *albVerifier
	roleOf func(email string) string
	// refused is told of a request that the role of id may not send.
	refused func(r *http.Request, id Identity)
	// tokenRefused is told of a request with the token that the TCP
	// address does not take.
	tokenRefused func(r *http.Request)
	// oauthIdentity is who an access token of acron is of on the path
	// (limited: a person who could change with a wider scope); nil when acron
	// is no authorization server. challenge is the WWW-Authenticate of /mcp.
	oauthIdentity func(ctx context.Context, token, path string) (Identity, bool, error)
	challenge     func(errCode, scope string) string
}

// needsWrite reports whether a request that no method of the jobs service
// serves changes something, which a role that only reads may not send: all
// but GET and HEAD, and the logout. The methods of the jobs service (the
// REST API under /api/ and the MCP tools on /mcp) check the role of each
// call themselves (access), on the request as Goa decoded it.
func needsWrite(r *http.Request) bool {
	switch {
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		return false
	case r.URL.Path == "/logout" || jobsPath(r.URL.Path):
		return false
	}
	return true
}

// newKey is the value of a new API key.
func newKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "acron_" + hex.EncodeToString(b), nil
}
