package robustio

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRenameAndReadFile(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Rename(src, dst); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadFile(dst); err != nil || string(b) != "new" {
		t.Errorf("read %q, %v", b, err)
	}
}

// An error that does not come and go is not retried.
func TestNotRetried(t *testing.T) {
	dir := t.TempDir()
	start := time.Now()
	if _, err := ReadFile(filepath.Join(dir, "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("read a file that is not there: %v", err)
	}
	if err := Rename(filepath.Join(dir, "none"), filepath.Join(dir, "dst")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("rename a file that is not there: %v", err)
	}
	if d := time.Since(start); d > retryFor/2 {
		t.Errorf("took %v", d)
	}
}
