package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuditAction(t *testing.T) {
	for _, tt := range []struct {
		method, path, body string
		action, target     string
		ok                 bool
	}{
		{"GET", "/api/jobs", "", "", "", false},
		{"POST", "/api/schedule/preview", "{}", "", "", false},
		{"POST", "/api/jobs", `{"name":"a"}`, "create_job", "job:a", true},
		{"PATCH", "/api/jobs/a", "{}", "update_job", "job:a", true},
		{"DELETE", "/api/jobs/a", "", "delete_job", "job:a", true},
		{"POST", "/api/jobs/a/run", "", "run_job", "job:a", true},
		{"POST", "/api/jobs/a/dry-run", "", "dry_run_job", "job:a", true},
		{"POST", "/api/jobs/a/items/reset", "{}", "reset_items", "job:a", true},
		{"POST", "/api/jobs/a/runs/12/rerun", "", "rerun_job", "job:a", true},
		{"POST", "/api/jobs/pause", "{}", "pause_jobs", "jobs", true},
		{"POST", "/api/groups", `{"name":"g"}`, "create_group", "group:g", true},
		{"DELETE", "/api/groups/g", "", "delete_group", "group:g", true},
		{"POST", "/mcp", `{"method":"tools/call","params":{"name":"run_job","arguments":{"name":"a"}}}`, "run_job", "job:a", true},
		{"POST", "/mcp", `{"method":"tools/call","params":{"name":"update_group","arguments":{"name":"g"}}}`, "update_group", "group:g", true},
		{"POST", "/mcp", `{"method":"tools/call","params":{"name":"list_jobs","arguments":{}}}`, "", "", false},
		{"POST", "/mcp", `{"method":"tools/list"}`, "", "", false},
		{"POST", "/mcp", `{"method":"tools/call","Method":"tools/list","params":{"name":"run_job","arguments":{"name":"a"}}}`, "mcp", "unknown", true},
		{"POST", "/mcp", `{"method":"tools/call","params":{"name":"run_job","Name":"list_jobs","arguments":{"name":"a"}}}`, "mcp", "unknown", true},
		{"POST", "/local/keys", `{"name":"ci","role":"write"}`, "create_key", "key:ci", true},
		{"DELETE", "/local/keys/ci", "", "delete_key", "key:ci", true},
		{"DELETE", "/local/sessions", "", "end_sessions", "sessions", true},
		{"DELETE", "/local/oauth?email=A@example.com&client=acron_client_1", "", "revoke_mcp", "person:a@example.com client:acron_client_1", true},
		{"DELETE", "/local/oauth?family=0a1b", "", "revoke_mcp", "family:0a1b", true},
		{"DELETE", "/local/oauth?family=0123456789abcdef0123456789abcdef", "", "revoke_mcp", "family:01234567…", true},
		{"GET", "/local/oauth", "", "", "", false},
		{"POST", "/local/login-code", "", "", "", false},
		{"POST", "/oauth/register", "{}", "", "", false},
		{"POST", "/oauth/consent", "", "", "", false},
		{"POST", "/oauth/token", "", "", "", false},
		{"POST", "/oauth/revoke", "", "", "", false},
	} {
		r := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
		action, target, ok := auditAction(r)
		if action != tt.action || target != tt.target || ok != tt.ok {
			t.Errorf("%s %s: %q %q %v, want %q %q %v", tt.method, tt.path, action, target, ok, tt.action, tt.target, tt.ok)
		}
	}
}

func TestAuditRecord(t *testing.T) {
	s, st := newKeyServer(t)
	s.SetAudit(st)
	reader := makeKey(t, s, "monitor", "read")
	writer := makeKey(t, s, "ci", "write")
	h := s.Handler()
	get(h, "POST", "/api/jobs/a/run", nil, map[string]string{"Authorization": "Bearer " + writer})
	get(h, "POST", "/api/jobs/a/run", nil, map[string]string{"Authorization": "Bearer " + reader}) // refused
	get(h, "GET", "/api/jobs", nil, map[string]string{"Authorization": "Bearer " + reader})        // not recorded
	w := httptest.NewRecorder()
	s.LocalHandler().ServeHTTP(w, httptest.NewRequest("DELETE", "/local/keys/monitor", nil))

	es, err := st.Audit(context.Background(), "", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range es {
		got = append(got, e.Kind+":"+e.Name+" "+e.Action+" "+e.Target+" "+itoa(e.Status))
	}
	want := []string{
		"socket:local delete_key key:monitor 204",
		"key:monitor run_job job:a 403",
		"key:ci run_job job:a 418",
		"socket:local create_key key:ci 201",
		"socket:local create_key key:monitor 201",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// The record of a target, on the TCP address.
	w = get(h, "GET", "/audit?target=job:a&limit=1", nil, map[string]string{"Authorization": "Bearer " + writer})
	var res struct {
		Entries []struct {
			Name   string `json:"name"`
			Action string `json:"action"`
			Status int    `json:"status"`
		} `json:"entries"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &res) != nil || len(res.Entries) != 1 || res.Entries[0].Name != "monitor" || res.Entries[0].Status != 403 {
		t.Errorf("GET /audit: %d %s", w.Code, w.Body)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
