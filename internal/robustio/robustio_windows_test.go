//go:build windows

package robustio

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A file that another holder has open, as os.Open opens it, is replaced
// once the holder closes it; os.Rename alone fails while it is open, as
// when a command read the credentials while another saved them.
func TestRenameOverOpenFile(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(src, dst); err == nil || !ephemeral(err) {
		t.Errorf("os.Rename over an open file: %v, want ERROR_ACCESS_DENIED", err)
	}
	done := make(chan error, 1)
	go func() { done <- Rename(src, dst) }()
	time.Sleep(200 * time.Millisecond)
	f.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "new" {
		t.Errorf("read %q, %v", b, err)
	}
}
