package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	genlocal "github.com/ikawaha/acron/gen/local"
	goa "goa.design/goa/v3/pkg"
)

// countLocalAccess counts the calls of LocalAccess by method.
type countLocalAccess map[string]int

func (c countLocalAccess) LocalAccess(_ context.Context, info genlocal.LocalAccessInfo, _ goa.Endpoint) (any, error) {
	c[info.Method()]++
	return nil, nil
}

// Every method of the local service has LocalAccess, which lets in the
// socket only.
func TestLocalAccess(t *testing.T) {
	c := countLocalAccess{}
	e := genlocal.NewEndpoints(localService{&Server{}}, c)
	e.LoginCode(context.Background(), nil)
	e.EndSessions(context.Background(), nil)
	e.ListKeys(context.Background(), nil)
	e.CreateKey(context.Background(), &genlocal.CreateKeyPayload{})
	e.DeleteKey(context.Background(), &genlocal.DeleteKeyPayload{})
	e.ListOauth(context.Background(), nil)
	e.RevokeOauth(context.Background(), &genlocal.RevokeOauthPayload{})
	e.PrepareStop(context.Background(), &genlocal.PrepareStopPayload{})
	e.Shutdown(context.Background(), nil)
	if len(c) != len(genlocal.MethodNames) {
		t.Errorf("LocalAccess on %v of %v", c, genlocal.MethodNames)
	}
	for m, n := range c {
		if n != 1 {
			t.Errorf("%s: %d", m, n)
		}
	}
	stopped := false
	s := &Server{shutdown: func() { stopped = true }}
	e = genlocal.NewEndpoints(localService{s}, localAccess{})
	for _, id := range []Identity{{}, {Kind: KindKey, Name: "ci", Role: "write"}, {Kind: KindSession, Role: "write"}, {Kind: KindUser, Name: "a@example.com", Role: "write"}} {
		if _, err := e.Shutdown(WithIdentity(context.Background(), id), nil); errorStatus(err) != http.StatusForbidden || stopped {
			t.Errorf("%+v: %v, stopped %v", id, err, stopped)
		}
	}
	if _, err := e.Shutdown(WithIdentity(context.Background(), socketIdentity), nil); err != nil || !stopped {
		t.Errorf("the socket: %v, stopped %v", err, stopped)
	}
}

// prepare_stop tells the daemon whether its stop keeps the runs going on,
// from the socket only.
func TestPrepareStop(t *testing.T) {
	var told []bool
	s := &Server{prepareStop: func(keep bool) { told = append(told, keep) }}
	e := genlocal.NewEndpoints(localService{s}, localAccess{})
	if _, err := e.PrepareStop(WithIdentity(context.Background(), Identity{Kind: KindKey, Name: "ci", Role: "write"}), &genlocal.PrepareStopPayload{KeepRuns: true}); errorStatus(err) != http.StatusForbidden {
		t.Errorf("a key: %v", err)
	}
	for _, keep := range []bool{true, false} {
		if _, err := e.PrepareStop(WithIdentity(context.Background(), socketIdentity), &genlocal.PrepareStopPayload{KeepRuns: keep}); err != nil {
			t.Fatal(err)
		}
	}
	if len(told) != 2 || !told[0] || told[1] {
		t.Errorf("told %v, want [true false]", told)
	}
}

// The TCP address does not serve the local service, whatever the identity.
func TestLocalNotOnTCP(t *testing.T) {
	s, _ := newKeyServer(t)
	stopped := false
	s.SetShutdown(func() { stopped = true })
	writer := makeKey(t, s, "ci", "write")
	for _, tt := range []struct{ method, path string }{
		{"GET", "/local/keys"}, {"POST", "/local/keys"}, {"DELETE", "/local/keys/ci"}, {"POST", "/local/login-code"},
		{"DELETE", "/local/sessions"}, {"GET", "/local/oauth"}, {"DELETE", "/local/oauth?email=a@example.com"}, {"POST", "/local/shutdown"},
	} {
		if w := get(s.Handler(), tt.method, tt.path, nil, map[string]string{"Authorization": "Bearer " + writer}); w.Code != http.StatusNotFound {
			t.Errorf("%s %s on TCP: %d %s", tt.method, tt.path, w.Code, w.Body)
		}
	}
	if stopped {
		t.Error("TCP stopped the daemon")
	}
}

// The name and the role of a new key are checked: by the design (form,
// read or write) and by the method (not default).
func TestCreateKeyChecks(t *testing.T) {
	s, _ := newKeyServer(t)
	local := s.LocalHandler()
	for _, body := range []string{`{"name":"default","role":"read"}`, `{"name":"Bad Name","role":"read"}`, `{"name":"x","role":"admin"}`, `{"name":"x"}`, `nope`} {
		w := httptest.NewRecorder()
		local.ServeHTTP(w, httptest.NewRequest("POST", "/local/keys", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}
