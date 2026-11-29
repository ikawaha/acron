//go:build windows

package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTaskEndToEnd registers the task of the daemon with the Task Scheduler,
// starts it, talks to the daemon over the socket, stops it and removes it,
// with an acron.exe built from this package and a data directory of its own.
// It changes the tasks of the machine, so it runs only with
// ACRON_TEST_SCHTASKS=1 (in CI).
func TestTaskEndToEnd(t *testing.T) {
	if os.Getenv("ACRON_TEST_SCHTASKS") != "1" {
		t.Skip("set ACRON_TEST_SCHTASKS=1 to register a task of the Task Scheduler")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "acron.exe")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	home, err := os.MkdirTemp("", "acr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	run := func(args ...string) (string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "ACRON_HOME="+home, "ACRON_ADDR="+addr)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("install"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		if out, err := run("uninstall"); err != nil {
			t.Logf("uninstall: %v\n%s", err, out)
		}
	})
	if b, err := os.ReadFile(filepath.Join(home, serviceEnvFile)); err != nil || !strings.Contains(string(b), "ACRON_HOME="+home) {
		t.Errorf("service.env = %q, %v", b, err)
	}
	if out, err := run("start"); err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	var status string
	deadline := time.Now().Add(60 * time.Second)
	for {
		out, err := run("status")
		if err == nil {
			status = out
			break
		}
		if time.Now().After(deadline) {
			name, _ := exec.Command("schtasks.exe", "/Query", "/FO", "LIST", "/V").CombinedOutput()
			log, _ := os.ReadFile(filepath.Join(home, "daemon.log"))
			t.Fatalf("the daemon of the task did not answer: %v\n%s\n-- daemon.log:\n%s\n-- tasks:\n%.4000s", err, out, log, name)
		}
		time.Sleep(time.Second)
	}
	if !strings.Contains(status, "data "+home) {
		t.Errorf("status:\n%s", status)
	}
	if out, err := run("stop"); err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	if out, err := run("status"); err == nil {
		t.Errorf("the daemon answers after stop:\n%s", out)
	}
	if out, err := run("uninstall"); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
}
