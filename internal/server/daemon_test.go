package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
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

// Every method of the daemon service only reads and has ReadAccess, and a
// call with no identity is refused.
func TestDaemonAccess(t *testing.T) {
	c := countDaemonAccess{}
	e := gendaemon.NewEndpoints(daemonService{&Server{}}, c)
	e.Whoami(context.Background(), nil)
	e.Audit(context.Background(), &gendaemon.AuditPayload{})
	if len(gendaemon.MethodNames) != 2 || c["Whoami"] != 1 || c["Audit"] != 1 {
		t.Errorf("access of %v: %v", gendaemon.MethodNames, c)
	}
	e = gendaemon.NewEndpoints(daemonService{&Server{}}, daemonAccess{})
	if _, err := e.Whoami(context.Background(), nil); errorStatus(err) != http.StatusForbidden {
		t.Errorf("whoami with no identity: %v", err)
	}
}

// /whoami tells the identity on the TCP address and the socket, and /audit
// pages the record, both through the daemon service, never kept by a cache.
func TestWhoamiAndAudit(t *testing.T) {
	s, st := newKeyServer(t)
	s.SetAudit(st)
	reader := makeKey(t, s, "monitor", "read")
	for i := range 3 {
		makeKey(t, s, "k"+strconv.Itoa(i), "write")
	}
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

	page := func(q string) (ids []int64) {
		t.Helper()
		w := get(s.Handler(), "GET", "/audit"+q, nil, bearer)
		var res struct {
			Entries []struct {
				ID     int64  `json:"id"`
				At     string `json:"at"`
				Action string `json:"action"`
			} `json:"entries"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &res) != nil || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("audit%s: %d %s", q, w.Code, w.Body)
		}
		for _, e := range res.Entries {
			if e.Action != "create_key" || e.At == "" {
				t.Errorf("audit%s: %+v", q, e)
			}
			ids = append(ids, e.ID)
		}
		return ids
	}
	all := page("")
	if len(all) != 4 {
		t.Fatalf("audit: %v", all)
	}
	if got := page("?limit=2"); len(got) != 2 || got[0] != all[0] {
		t.Errorf("limit=2: %v", got)
	}
	if got := page("?limit=0"); len(got) != 4 {
		t.Errorf("limit=0 is the default: %v", got)
	}
	if got := page("?limit=2&before=" + strconv.FormatInt(all[1], 10)); len(got) != 2 || got[0] != all[2] {
		t.Errorf("before: %v, all %v", got, all)
	}
	if got := page("?target=key:monitor"); len(got) != 1 {
		t.Errorf("target: %v", got)
	}

	// Without the audit, not found.
	plain, _ := newTestServer()
	if w := get(plain.Handler(), "GET", "/audit", nil, map[string]string{"Authorization": "Bearer secret"}); w.Code != http.StatusUnauthorized {
		t.Errorf("the token on TCP: %d", w.Code)
	}
	lw = httptest.NewRecorder()
	plain.LocalHandler().ServeHTTP(lw, httptest.NewRequest("GET", "/audit", nil))
	if lw.Code != http.StatusNotFound {
		t.Errorf("no audit: %d %s", lw.Code, lw.Body)
	}
}
