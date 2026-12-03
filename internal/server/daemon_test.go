package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	gendaemon "github.com/ikawaha/acron/gen/daemon"
	goa "goa.design/goa/v3/pkg"
)

// countDaemonAccess counts the calls of the access of the daemon service.
type countDaemonAccess map[string]int

func (c countDaemonAccess) ReadAccess(_ context.Context, info gendaemon.ReadAccessInfo, _ goa.Endpoint) (any, error) {
	c[info.Method()]++
	return nil, nil
}

// The method of the daemon service only reads and has ReadAccess, and a
// call with no identity is refused.
func TestDaemonAccess(t *testing.T) {
	c := countDaemonAccess{}
	e := gendaemon.NewEndpoints(daemonService{}, c)
	e.Whoami(context.Background(), nil)
	if len(gendaemon.MethodNames) != 1 || c["Whoami"] != 1 {
		t.Errorf("access of %v: %v", gendaemon.MethodNames, c)
	}
	e = gendaemon.NewEndpoints(daemonService{}, daemonAccess{})
	if _, err := e.Whoami(context.Background(), nil); errorStatus(err) != http.StatusForbidden {
		t.Errorf("whoami with no identity: %v", err)
	}
}

// /whoami tells the identity on the TCP address and the socket, through the
// daemon service, never kept by a cache; /audit is the audit method of the
// jobs service, on the same path.
func TestWhoamiAndAudit(t *testing.T) {
	s, _ := newKeyServer(t)
	reader := makeKey(t, s, "monitor", "read")
	bearer := map[string]string{"Authorization": "Bearer " + reader}
	w := get(s.Handler(), "GET", "/whoami", nil, bearer)
	if w.Code != http.StatusOK || w.Body.String() != `{"kind":"key","name":"monitor","role":"read"}`+"\n" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("whoami: %d %q %q", w.Code, w.Body, w.Header().Get("Cache-Control"))
	}
	lw := httptest.NewRecorder()
	s.LocalHandler().ServeHTTP(lw, httptest.NewRequest("GET", "/whoami", nil))
	if lw.Code != http.StatusOK || lw.Body.String() != `{"kind":"socket","name":"local","role":"write"}`+"\n" {
		t.Errorf("whoami on the socket: %d %q", lw.Code, lw.Body)
	}
	fakeMethod = ""
	w = get(s.Handler(), "GET", "/audit?target=job:a&limit=3", nil, bearer)
	if w.Code != http.StatusOK || fakeMethod != "Audit" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("audit: %d %q %q %s", w.Code, fakeMethod, w.Header().Get("Cache-Control"), w.Body)
	}
}
