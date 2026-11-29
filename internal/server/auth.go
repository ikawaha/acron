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
)

// The kinds of the identities of the requests on the TCP address.
const (
	KindToken   = "token"   // the token of the data directory
	KindKey     = "key"     // an API key
	KindSession = "session" // a login of the dashboard (acron ui)
	KindUser    = "user"    // a person the load balancer logged in (server mode)
)

// Identity is who sent a request on the TCP address, and its role
// (store.RoleRead or store.RoleWrite).
type Identity struct {
	Kind string
	Name string
	Role string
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
	token   string
	addr    string
	session func(http.ResponseWriter, *http.Request) bool
	keys    APIKeys // nil for none
	// The host and the origin of the server mode; empty for none.
	publicHost, publicOrigin string
	// alb checks who the people are, and roleOf gives their role ("" for
	// none); nil for no load balancer.
	alb    *albVerifier
	roleOf func(email string) string
	// refused is told of a request that the role of id may not send.
	refused func(r *http.Request, id Identity)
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
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if err := json.Unmarshal(b, &msg); err != nil {
		return true, nil // not one message: refuse rather than guess
	}
	return msg.Method == "tools/call" && !readOnlyTools[msg.Params.Name], nil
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
