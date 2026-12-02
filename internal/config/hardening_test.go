package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// An address with characters not ASCII is no one of the lists:
// strings.ToLower would fold U+212A (the sign of Kelvin) into k.
func TestLowerEmail(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{" Alice@Example.COM ", "alice@example.com", true},
		{"K@example.com", "K@example.com", false},
		{"bob@exİample.com", "bob@exİample.com", false},
		{"", "", true},
	} {
		if got, ok := LowerEmail(tc.in); got != tc.want || ok != tc.ok {
			t.Errorf("%q: %q %v, want %q %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	s := Server{Writers: []string{"k@example.com"}, Readers: []string{"*@example.com"}, MCPWriters: []string{"k@example.com"}}
	if r := s.RoleOf("K@example.com"); r != "" {
		t.Errorf("the sign of Kelvin: %q", r)
	}
	if r := s.MCPRoleOf("K@example.com"); r != "read" {
		t.Errorf("the sign of Kelvin over MCP: %q", r)
	}
	if r := s.RoleOf("K@Example.com"); r != "write" {
		t.Errorf("ASCII: %q", r)
	}

	c := &Config{Home: t.TempDir()}
	if err := os.WriteFile(c.FilePath(), []byte("server:\n  url: https://acron.example.internal\n  alb: {region: ap-northeast-1, signer: \"arn:aws:elasticloadbalancing:x\"}\n  users: {write: [\"K@example.com\"]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Server(); err == nil || !strings.Contains(err.Error(), "ASCII") {
		t.Errorf("an address not ASCII in server.users: %v", err)
	}
}

// The file of the secret of the client is the user's only.
func TestSecretFileOfTheUserOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no bits of the group and the others")
	}
	c := &Config{Home: t.TempDir()}
	secret := filepath.Join(c.Home, "google-secret")
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.FilePath(), []byte("server:\n  url: https://acron.example.internal\n  users: {write: [alice@example.com]}\n  oidc:\n    issuer: https://accounts.google.com\n    client_id: abc\n    client_secret_file: google-secret\n    hosted_domain: example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Server(); err != nil {
		t.Fatalf("0600: %v", err)
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o620} {
		if err := os.Chmod(secret, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Server(); err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("%04o: %v", mode, err)
		}
	}
}
