package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ikawaha/acron/internal/localsock"
)

// acron audit reads the record of operations from the daemon (the daemon
// service of the design, on the socket): who made what, on what, and how it
// ended.
func TestAuditCommand(t *testing.T) {
	if !localsock.Supported {
		t.Skip("no socket on this system")
	}
	cfg := testConfig(t)
	startDaemon(t, cfg)
	var buf bytes.Buffer
	old := stdout
	stdout = &buf
	defer func() { stdout = old }()
	if err := cmdToken(cfg, []string{"create", "-role", "read", "monitor"}); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := cmdAudit(cfg, []string{"-n", "5"}); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "socket:local") || !strings.Contains(out, "create_key") || !strings.Contains(out, "key:monitor") || !strings.Contains(out, "201") {
		t.Errorf("acron audit:\n%s", out)
	}
}
