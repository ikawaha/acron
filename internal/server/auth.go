package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/store"
	"goa.design/goa/v3/jsonrpc"
)

// The kinds of the identities of the requests on the TCP address.
const (
	KindToken   = "token"   // the token of the data directory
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
	// token is the token of the data directory, and tcpToken whether the
	// TCP address takes it (see Server.tcpToken).
	token    string
	tcpToken bool
	addr     string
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

// readOnlyTools are the MCP tools that a role that reads may call: those
// that change nothing and run nothing (dry_run_job runs the check of a job).
var readOnlyTools = map[string]bool{
	"list_jobs": true, "get_job": true, "get_log": true, "list_runs": true, "list_events": true,
	"list_items": true, "list_queue": true, "list_groups": true, "get_group": true,
}

// needsWrite reports whether a request changes or runs something, which a
// role that only reads may not: all but GET and HEAD, the preview of a
// schedule and the logout, and for MCP the calls of the tools that are not
// readOnlyTools. It reads the body of an MCP request, and leaves it to be
// read again.
func needsWrite(r *http.Request) (bool, error) {
	switch {
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		return false, nil
	case r.URL.Path == "/api/schedule/preview" || r.URL.Path == "/logout":
		return false, nil
	case r.URL.Path != "/mcp":
		return true, nil
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	if err != nil {
		return false, fmt.Errorf("read the request: %w", err)
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	m := readMCP(b)
	if m.ambiguous {
		return true, nil // refuse rather than guess
	}
	return m.method == "tools/call" && !readOnlyTools[m.tool], nil
}

// mcpMessage is what an MCP request asks: its method, and for tools/call the
// tool and the name in its arguments (the job or the group).
type mcpMessage struct {
	method, tool, target string
	// ambiguous is a request whose method or tool the parts of the daemon
	// may read differently, or that is not one message: see readMCP.
	ambiguous bool
}

// repeatedKeys reports whether the JSON object b has a key more than once,
// counting keys that differ only in case as one; false for what is not an
// object.
func repeatedKeys(b []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return true
		}
		k := strings.ToLower(t.(string))
		if seen[k] {
			return true
		}
		seen[k] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return true
		}
	}
	return false
}

// readMCP reads an MCP request the ways the MCP server does, and tells it
// ambiguous when they differ. The server reads the envelope with
// jsonrpc.RawRequest (keys as they are written), the name of the tool
// both from a map of params (as written) and into a struct (keys in any
// case, the last of keys given twice): a request with "method" and
// "Method", or "name" and "Name", would be read as a tool that only reads
// here and run as another there. A key given twice (in any case) at the top
// or in params is ambiguous too. No client of MCP writes such keys.
func readMCP(b []byte) mcpMessage {
	var env jsonrpc.RawRequest
	if err := env.UnmarshalJSON(b); err != nil || env.Invalid {
		return mcpMessage{ambiguous: true} // not one message (a batch, say)
	}
	// A key given twice, or in two cases, is read differently by parsers
	// that take the first, the last or only the exact one.
	if repeatedKeys(b) || repeatedKeys(env.Params) {
		return mcpMessage{method: env.Method, ambiguous: true}
	}
	var loose struct {
		Method string `json:"method"`
		Params struct {
			Name      string `json:"name"`
			Arguments struct {
				Name string `json:"name"`
			} `json:"arguments"`
		} `json:"params"`
	}
	if json.Unmarshal(b, &loose) != nil || loose.Method != env.Method {
		return mcpMessage{method: env.Method, ambiguous: true}
	}
	m := mcpMessage{method: env.Method}
	if env.Method != "tools/call" {
		return m
	}
	var params map[string]json.RawMessage
	var name string
	if json.Unmarshal(env.Params, &params) != nil || json.Unmarshal(params["name"], &name) != nil || name != loose.Params.Name {
		m.ambiguous = true
		return m
	}
	m.tool, m.target = name, loose.Params.Arguments.Name
	return m
}

// keyName is the form of the name of an API key.
var keyName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// newKey is the value of a new API key.
func newKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "acron_" + hex.EncodeToString(b), nil
}

// handleOAuthTokens serves the authorizations of the MCP clients (OAuth) on
// the socket: GET /local/oauth lists the families of tokens not expired,
// DELETE /local/oauth?email=&client=&family= takes back those matching all
// given (one at least), with the consents of a person or a client.
func (s *Server) handleOAuthTokens(root *http.ServeMux) {
	root.HandleFunc("GET /local/oauth", func(w http.ResponseWriter, r *http.Request) {
		if s.oauth == nil {
			http.Error(w, "acron is not the authorization server of its MCP (server.oidc)", http.StatusNotFound)
			return
		}
		fs, err := s.oauth.st.OAuthFamilies(r.Context(), s.oauth.now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		type family struct {
			Family      string    `json:"family"`
			Email       string    `json:"email"`
			ClientID    string    `json:"client_id"`
			ClientName  string    `json:"client_name"`
			Scope       string    `json:"scope"`
			Resource    string    `json:"resource"`
			RefreshedAt time.Time `json:"refreshed_at"`
			ExpiresAt   time.Time `json:"expires_at"`
		}
		out := []family{}
		for _, f := range fs {
			out = append(out, family{f.Family, f.Email, f.ClientID, f.ClientName, f.Scope, f.Resource, f.RefreshedAt, f.ExpiresAt})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"families": out})
	})
	root.HandleFunc("DELETE /local/oauth", func(w http.ResponseWriter, r *http.Request) {
		if s.oauth == nil {
			http.Error(w, "acron is not the authorization server of its MCP (server.oidc)", http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		email := strings.ToLower(strings.TrimSpace(q.Get("email")))
		client, family := strings.TrimSpace(q.Get("client")), strings.TrimSpace(q.Get("family"))
		if email == "" && client == "" && family == "" {
			http.Error(w, "give email, client or family", http.StatusBadRequest)
			return
		}
		// The codes given and not exchanged go too: a family has no code.
		if family == "" {
			s.oauth.dropCodes(email, client)
		}
		n, err := s.oauth.st.RevokeOAuth(r.Context(), email, client, family)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]int{"families": n})
	})
}

// handleKeys serves the API keys on the socket: GET /local/keys lists them,
// POST /local/keys {"name", "role"} makes one and gives its value once,
// DELETE /local/keys/{name} removes one.
func (s *Server) handleKeys(root *http.ServeMux) {
	reply := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	root.HandleFunc("GET /local/keys", func(w http.ResponseWriter, r *http.Request) {
		if s.keys == nil {
			http.Error(w, "no API keys", http.StatusNotFound)
			return
		}
		keys, err := s.keys.APIKeys(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		type key struct {
			Name       string     `json:"name"`
			Role       string     `json:"role"`
			CreatedAt  time.Time  `json:"created_at"`
			LastUsedAt *time.Time `json:"last_used_at,omitempty"`
		}
		out := []key{}
		for _, k := range keys {
			out = append(out, key{k.Name, k.Role, k.CreatedAt, k.LastUsedAt})
		}
		reply(w, http.StatusOK, map[string]any{"keys": out})
	})
	root.HandleFunc("POST /local/keys", func(w http.ResponseWriter, r *http.Request) {
		if s.keys == nil {
			http.Error(w, "no API keys", http.StatusNotFound)
			return
		}
		var in struct {
			Name string `json:"name"`
			Role string `json:"role"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "give {\"name\", \"role\"}", http.StatusBadRequest)
			return
		}
		if !keyName.MatchString(in.Name) || in.Name == "default" {
			http.Error(w, fmt.Sprintf("name %q: give lowercase letters, digits, _, . and - (64 at most), not default", in.Name), http.StatusBadRequest)
			return
		}
		if in.Role != store.RoleRead && in.Role != store.RoleWrite {
			http.Error(w, fmt.Sprintf("role %q: give read or write", in.Role), http.StatusBadRequest)
			return
		}
		value, err := newKey()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := s.keys.CreateAPIKey(r.Context(), in.Name, in.Role, sessionHash(value), time.Now()); err != nil {
			code := http.StatusInternalServerError
			if errors.Is(err, store.ErrKeyExists) {
				code = http.StatusConflict
			}
			http.Error(w, err.Error(), code)
			return
		}
		reply(w, http.StatusCreated, map[string]string{"name": in.Name, "role": in.Role, "key": value})
	})
	root.HandleFunc("DELETE /local/keys/{name}", func(w http.ResponseWriter, r *http.Request) {
		if s.keys == nil {
			http.Error(w, "no API keys", http.StatusNotFound)
			return
		}
		ok, err := s.keys.DeleteAPIKey(r.Context(), strings.TrimSpace(r.PathValue("name")))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no such key", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
