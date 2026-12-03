package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ikawaha/acron/internal/localsock"
)

// The commands of the local service (API keys, authorizations of OAuth,
// logins of the dashboard) reach the daemon over its socket through the
// generated client, and tell the errors of the daemon.
func TestLocalCommands(t *testing.T) {
	if !localsock.Supported {
		t.Skip("no socket on this system")
	}
	cfg := testConfig(t)
	startDaemon(t, cfg)
	var buf bytes.Buffer
	old := stdout
	stdout = &buf
	defer func() { stdout = old }()
	run := func(f func() error) string {
		t.Helper()
		buf.Reset()
		if err := f(); err != nil {
			return "error: " + err.Error()
		}
		return buf.String()
	}
	for _, tt := range []struct {
		name string
		f    func() error
		want []string
	}{
		{"create", func() error { return cmdToken(cfg, []string{"create", "-role", "write", "ci"}) }, []string{"created the API key ci (write)", "acron_"}},
		{"create again", func() error { return cmdToken(cfg, []string{"create", "ci"}) }, []string{"error: create the key:", "exists"}},
		{"create default", func() error { return cmdToken(cfg, []string{"create", "default"}) }, []string{"error: create the key:", "default"}},
		{"ls", func() error { return cmdToken(cfg, []string{"ls"}) }, []string{"NAME", "ci", "write", "-"}},
		{"rm", func() error { return cmdToken(cfg, []string{"rm", "ci"}) }, []string{"removed the API key ci"}},
		{"rm again", func() error { return cmdToken(cfg, []string{"rm", "ci"}) }, []string{"error: remove the key:", "no API key"}},
		{"oauth ls without the authorization server", func() error { return cmdOAuth(cfg, []string{"ls"}) }, []string{"error: list the authorizations:", "server.oidc"}},
		{"oauth rm without the authorization server", func() error { return cmdOAuth(cfg, []string{"rm", "-email", "a@example.com"}) }, []string{"error: take back the authorizations:", "server.oidc"}},
		{"ui -logout", func() error { return logoutAll(cfg) }, []string{"ended 0 logins of the dashboard"}},
	} {
		got := run(tt.f)
		for _, w := range tt.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q, want %q", tt.name, got, w)
			}
		}
	}
	u, err := loginURL(cfg)
	if err != nil || !strings.HasPrefix(u, "http://"+cfg.Addr+"/login?code=") {
		t.Errorf("login URL: %q %v", u, err)
	}
}
