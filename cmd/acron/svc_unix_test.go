//go:build !windows

package main

import (
	"bytes"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/config"
)

// buildForService builds acron from this package, and returns a function
// that runs it with a data directory and an address of its own, and that
// directory. The directory is short, for the path of the socket.
func buildForService(t *testing.T) (string, func(args ...string) (string, error), string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "acron")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	home, err := os.MkdirTemp("/tmp", "acr")
	if err != nil {
		t.Fatal(err)
	}
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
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
	return bin, run, home
}

// waitStatus waits for the daemon of home to answer acron status.
func waitStatus(t *testing.T, run func(args ...string) (string, error), home string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		out, err := run("status")
		if err == nil {
			if !strings.Contains(out, "data "+home) {
				t.Errorf("status:\n%s", out)
			}
			return
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(home, "daemon.log"))
			svc, _ := os.ReadFile(filepath.Join(home, "service.log"))
			t.Fatalf("the daemon did not answer: %v\n%s\n-- daemon.log:\n%s\n-- service.log:\n%s", err, out, log, svc)
		}
		time.Sleep(time.Second)
	}
}

// daemonPID is the process of the daemon of bin, or 0 when none runs.
func daemonPID(bin string) int {
	out, err := exec.Command("pgrep", "-f", bin+" daemon").Output()
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.Fields(string(out))[0])
	return pid
}

// killAndWaitRestart kills the daemon of bin, as a crash does, and waits
// for the service manager to start it again.
func killAndWaitRestart(t *testing.T, bin string, run func(args ...string) (string, error), home string) {
	t.Helper()
	pid := daemonPID(bin)
	if pid == 0 {
		t.Fatal("no daemon runs")
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		if p := daemonPID(bin); p != 0 && p != pid {
			if _, err := run("status"); err == nil {
				return
			}
		}
		if time.Now().After(deadline) {
			svc, _ := os.ReadFile(filepath.Join(home, "service.log"))
			t.Fatalf("the daemon was not started again after it was killed\n-- service.log:\n%s", svc)
		}
		time.Sleep(time.Second)
	}
}

// fakeManager records the actions of cmdService.
type fakeManager struct {
	calls []string
	exe   string
	env   map[string]string
	err   error
}

func (m *fakeManager) install(exe string, env map[string]string) error {
	m.calls, m.exe, m.env = append(m.calls, "install"), exe, env
	return m.err
}
func (m *fakeManager) uninstall() error { m.calls = append(m.calls, "uninstall"); return m.err }
func (m *fakeManager) start() error     { m.calls = append(m.calls, "start"); return m.err }
func (m *fakeManager) stop() error      { m.calls = append(m.calls, "stop"); return m.err }
func (m *fakeManager) restart() error   { m.calls = append(m.calls, "restart"); return m.err }
func (m *fakeManager) installed() bool  { return true }

func TestCmdService(t *testing.T) {
	setup := func(t *testing.T) (*fakeManager, *config.Config, *bytes.Buffer) {
		m := &fakeManager{}
		old, oldOut := serviceManagerOf, stdout
		serviceManagerOf = func(*config.Config) (serviceManager, error) { return m, nil }
		var buf bytes.Buffer
		stdout = &buf
		t.Cleanup(func() { serviceManagerOf, stdout = old, oldOut })
		cfg := &config.Config{Home: filepath.Join(t.TempDir(), "home"), Addr: "127.0.0.1:7399"}
		return m, cfg, &buf
	}
	t.Run("install", func(t *testing.T) {
		m, cfg, out := setup(t)
		if err := cmdService("install")(cfg, nil); err != nil {
			t.Fatal(err)
		}
		exe, _ := daemonExecutable()
		if m.exe != exe || m.env["ACRON_HOME"] != cfg.Home || m.env["ACRON_ADDR"] != cfg.Addr {
			t.Errorf("install(%q, %v)", m.exe, m.env)
		}
		if fi, err := os.Stat(cfg.Home); err != nil || !fi.IsDir() {
			t.Errorf("the data directory is not made: %v", err)
		}
		if !strings.Contains(out.String(), "acron start") {
			t.Errorf("out: %q", out)
		}
	})
	for _, action := range []string{"uninstall", "start", "stop", "restart"} {
		t.Run(action, func(t *testing.T) {
			m, cfg, out := setup(t)
			if err := cmdService(action)(cfg, nil); err != nil {
				t.Fatal(err)
			}
			if len(m.calls) != 1 || m.calls[0] != action || out.String() != action+": done\n" {
				t.Errorf("calls %q, out %q", m.calls, out)
			}
		})
	}
	t.Run("stop -keep", func(t *testing.T) {
		m, cfg, out := setup(t)
		if err := cmdService("stop")(cfg, []string{"-keep"}); err != nil {
			t.Fatal(err)
		}
		if len(m.calls) != 1 || m.calls[0] != "stop" || !strings.Contains(out.String(), "keep going under their supervisors") {
			t.Errorf("calls %q, out %q", m.calls, out)
		}
		if err := cmdService("stop")(cfg, []string{"now"}); err == nil {
			t.Error("stop now: no error")
		}
	})
	t.Run("an error names the action", func(t *testing.T) {
		m, cfg, out := setup(t)
		m.err = errors.New("boom")
		if err := cmdService("start")(cfg, nil); err == nil || err.Error() != "start: boom" {
			t.Errorf("err: %v", err)
		}
		if out.Len() != 0 {
			t.Errorf("out: %q", out)
		}
	})
	t.Run("unknown action", func(t *testing.T) {
		m, cfg, _ := setup(t)
		if err := cmdService("reload")(cfg, nil); err == nil || len(m.calls) != 0 {
			t.Errorf("err %v, calls %q", err, m.calls)
		}
	})
}

// installedManager is a fakeManager that tells whether it is installed.
type installedManager struct {
	fakeManager
	is bool
}

func (m *installedManager) installed() bool { return m.is }

func TestDaemonHint(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "acr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	cfg := &config.Config{Home: home, Addr: "127.0.0.1:7399"}
	m := &installedManager{}
	old := serviceManagerOf
	serviceManagerOf = func(*config.Config) (serviceManager, error) { return m, nil }
	t.Cleanup(func() { serviceManagerOf = old })

	if h := daemonHint(cfg); !strings.Contains(h, "acron install && acron start") || !strings.Contains(h, "/mcp") {
		t.Errorf("not registered: %q", h)
	}
	m.is = true
	if h := daemonHint(cfg); strings.Contains(h, "acron install") || !strings.Contains(h, "acron start") || !strings.Contains(h, filepath.Join(home)) {
		t.Errorf("registered, not running: %q", h)
	}
	// A socket of a process that is gone is not the daemon.
	if err := os.WriteFile(cfg.SocketPath(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if h := daemonHint(cfg); h == "" {
		t.Error("a file in place of the socket: no hint")
	}
	os.Remove(cfg.SocketPath())
	ln, err := net.Listen("unix", cfg.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	if h := daemonHint(cfg); h != "" {
		t.Errorf("running: %q", h)
	}
}

func TestCmdMCPPrintTellsOfTheDaemon(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "acr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	old, oldErr := serviceManagerOf, stderr
	serviceManagerOf = func(*config.Config) (serviceManager, error) { return &installedManager{}, nil }
	var buf bytes.Buffer
	stderr = &buf
	t.Cleanup(func() { serviceManagerOf, stderr = old, oldErr })
	if err := cmdMCP(&config.Config{Home: home, Addr: "127.0.0.1:7399"}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "acron install && acron start") {
		t.Errorf("stderr: %q", buf.String())
	}
}

// startSlowRun runs a job that ignores SIGTERM, so that the daemon takes a
// while (its stop_grace) to stop, and waits until it runs.
func startSlowRun(t *testing.T, run func(args ...string) (string, error)) {
	t.Helper()
	if out, err := run("create", "slow", "-schedule", "daily 03:00", "-command", "trap '' TERM; sleep 60", "-workdir", os.TempDir()); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if out, err := run("run", "slow"); err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, _ := run("ls", "-state", "running")
		if strings.Contains(out, "slow") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the slow job does not run:\n%s", out)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
