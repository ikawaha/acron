//go:build linux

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

// TestSystemdEndToEnd installs the systemd user unit of the daemon, starts
// it, talks to the daemon over the socket, stops it and removes it, with an
// acron built from this package and a data directory of its own. It
// changes the units of the user, so it runs only with ACRON_TEST_SYSTEMD=1
// (in CI).
func TestSystemdEndToEnd(t *testing.T) {
	if os.Getenv("ACRON_TEST_SYSTEMD") != "1" {
		t.Skip("set ACRON_TEST_SYSTEMD=1 to install a systemd user unit")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "acron")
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
		cmd.Env = append(os.Environ(), "ACRON_HOME="+home, "ACRON_ADDR="+addr, "PATH=/opt/a b/bin:"+os.Getenv("PATH"))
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
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	units := filepath.Join(userHome, ".config", "systemd", "user")
	unit, err := os.ReadFile(filepath.Join(units, "acron.service"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"WantedBy=default.target", "Environment=\"ACRON_HOME=" + home + "\"", "Environment=\"PATH=/opt/a b/bin:"} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("the unit has no %q:\n%s", want, unit)
		}
	}
	// Enabled: the user manager starts it at login.
	if _, err := os.Lstat(filepath.Join(units, "default.target.wants", "acron.service")); err != nil {
		t.Errorf("the unit is not wanted by default.target: %v", err)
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
			unitStatus, _ := exec.Command("systemctl", "--user", "status", "acron", "--no-pager").CombinedOutput()
			log, _ := os.ReadFile(filepath.Join(home, "daemon.log"))
			t.Fatalf("the daemon of the unit did not answer: %v\n%s\n-- daemon.log:\n%s\n-- systemctl status:\n%s", err, out, log, unitStatus)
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
	if _, err := os.Stat(filepath.Join(units, "acron.service")); !os.IsNotExist(err) {
		t.Errorf("the unit is left after uninstall: %v", err)
	}
}
