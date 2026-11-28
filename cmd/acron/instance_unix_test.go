//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockHome(t *testing.T) {
	home := t.TempDir()
	unlock, err := lockHome(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockHome(home); err == nil || !strings.Contains(err.Error(), "another acron daemon") {
		t.Errorf("second lock: %v", err)
	}
	unlock()
	unlock2, err := lockHome(home)
	if err != nil {
		t.Fatalf("lock after unlock: %v", err)
	}
	unlock2()
}

func TestOlderDaemon(t *testing.T) {
	dir := t.TempDir()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	// A process named acron, as a daemon of an older version is (a link:
	// macOS kills a copied binary whose signature does not match).
	fake := filepath.Join(dir, "acron")
	if err := os.Symlink(sleep, fake); err != nil {
		t.Fatal(err)
	}
	start := func(bin string) int {
		cmd := exec.Command(bin, "30")
		if err := cmd.Start(); err != nil {
			t.Skip(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		return cmd.Process.Pid
	}
	acronPID, otherPID := start(fake), start(sleep)
	logPath := filepath.Join(dir, "daemon.log")
	started := func(pid int) string {
		return fmt.Sprintf(`time=2026-11-28T10:00:00.000+09:00 level=INFO msg="acron started" version=v addr=http://127.0.0.1:7319 home=/h pid=%d`+"\n", pid)
	}
	const stopped = `time=2026-11-28T10:01:00.000+09:00 level=INFO msg="acron stopped"` + "\n"
	for _, tt := range []struct {
		name string
		log  string
		want int
	}{
		{"running", stopped + started(acronPID), acronPID},
		{"stopped", started(acronPID) + stopped, 0},
		{"pid of another program", started(otherPID), 0},
		{"pid gone", started(1 << 22), 0},
		{"no log", "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			os.Remove(logPath)
			if tt.log != "" {
				os.WriteFile(logPath, []byte(tt.log), 0o600)
			}
			if got := olderDaemon(logPath); got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
	os.WriteFile(logPath, []byte(started(acronPID)), 0o600)
	if _, err := lockHome(dir); err == nil || !strings.Contains(err.Error(), "older version") {
		t.Errorf("lockHome with an older daemon: %v", err)
	}
}
