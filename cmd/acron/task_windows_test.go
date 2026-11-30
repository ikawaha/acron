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

	"github.com/ikawaha/acron/internal/config"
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

func TestOldServiceInstalled(t *testing.T) {
	f := withFakeService(t)
	if !oldServiceInstalled() {
		t.Error("sc.exe query answered, but no old service")
	}
	if len(f.calls) != 1 || f.calls[0] != "sc.exe query acron" {
		t.Errorf("calls: %q", f.calls)
	}
	withFakeService(t, "sc.exe query")
	if oldServiceInstalled() {
		t.Error("sc.exe query failed (1060), but an old service")
	}
}

// TestInstallRefusesOldService makes a Windows service named acron, as an
// older acron registered, and tells that install refuses to register the
// task beside it. It needs an administrator and changes the services of the
// machine, so it runs only with ACRON_TEST_SCHTASKS=1 (in CI).
func TestInstallRefusesOldService(t *testing.T) {
	if os.Getenv("ACRON_TEST_SCHTASKS") != "1" {
		t.Skip("set ACRON_TEST_SCHTASKS=1 to make a Windows service")
	}
	if out, err := exec.Command("sc.exe", "query", "acron").CombinedOutput(); err == nil {
		t.Skipf("a service acron is there already:\n%s", out)
	}
	if out, err := exec.Command("sc.exe", "create", "acron", "binPath=", `C:\Windows\System32\cmd.exe`, "start=", "demand").CombinedOutput(); err != nil {
		t.Fatalf("sc.exe create: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("sc.exe", "delete", "acron").CombinedOutput(); err != nil {
			t.Logf("sc.exe delete: %v\n%s", err, out)
		}
	})
	bin := filepath.Join(t.TempDir(), "acron.exe")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	home := t.TempDir()
	cmd := exec.Command(bin, "install")
	cmd.Env = append(os.Environ(), "ACRON_HOME="+home, "ACRON_ADDR=127.0.0.1:7398")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "sc.exe delete acron") {
		t.Errorf("install beside an old service: %v\n%s", err, out)
	}
	name, err := cfgTaskName(&config.Config{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("schtasks", "/Query", "/TN", name).CombinedOutput(); err == nil {
		t.Errorf("a task was registered:\n%s", out)
	}
}

func TestServiceInstalled(t *testing.T) {
	cfg := &config.Config{Home: t.TempDir()}
	name, err := cfgTaskName(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f := withFakeService(t)
	if ok, err := serviceInstalled(cfg); err != nil || !ok {
		t.Errorf("serviceInstalled = %v, %v", ok, err)
	}
	if len(f.calls) != 1 || f.calls[0] != "schtasks /Query /TN "+name {
		t.Errorf("calls: %q", f.calls)
	}
	withFakeService(t, "schtasks /Query")
	if ok, _ := serviceInstalled(cfg); ok {
		t.Error("no task, but installed")
	}
}
