//go:build unix

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSecureHome(t *testing.T) {
	c := &Config{Home: filepath.Join(t.TempDir(), "home")}
	if fixed, err := c.SecureHome(); err != nil || fixed != nil {
		t.Fatalf("no directory yet: %q, %v", fixed, err)
	}
	if err := os.Mkdir(c.Home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.TokenPath(), []byte("t\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixed, err := c.SecureHome()
	if err != nil || len(fixed) != 2 {
		t.Fatalf("fixed %q, %v", fixed, err)
	}
	for path, want := range map[string]os.FileMode{c.Home: 0o700, c.TokenPath(): 0o600} {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != want {
			t.Errorf("%s: %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
	if fixed, err := c.SecureHome(); err != nil || fixed != nil {
		t.Errorf("again: %q, %v", fixed, err)
	}
	// A directory of another user is refused (root owns /).
	if os.Getuid() != 0 {
		if _, err := (&Config{Home: "/"}).SecureHome(); err == nil {
			t.Error("a directory of root was taken")
		}
	}
}
