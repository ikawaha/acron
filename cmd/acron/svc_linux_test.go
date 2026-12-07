//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func testSystemd(t *testing.T) *systemd {
	return &systemd{unit: filepath.Join(t.TempDir(), "systemd", "user", "acron.service"), name: "acron.service"}
}

func TestSystemd(t *testing.T) {
	t.Run("install writes and enables the unit", func(t *testing.T) {
		f := withFakeService(t)
		s := testSystemd(t)
		if err := s.install("/usr/local/bin/acron", map[string]string{"ACRON_HOME": "/h"}); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(s.unit)
		if err != nil || !strings.Contains(string(b), `ExecStart="/usr/local/bin/acron" "daemon"`) {
			t.Errorf("unit: %v\n%s", err, b)
		}
		want := []string{"systemctl --user daemon-reload", "systemctl --user enable acron.service"}
		if !reflect.DeepEqual(f.calls, want) {
			t.Errorf("calls: %q", f.calls)
		}
	})
	t.Run("start and restart need the unit", func(t *testing.T) {
		f := withFakeService(t)
		s := testSystemd(t)
		if err := s.start(); err == nil || !strings.Contains(err.Error(), "acron install") {
			t.Errorf("start: %v", err)
		}
		if err := s.restart(); err == nil {
			t.Error("restart: no error")
		}
		if err := s.stop(); err != nil {
			t.Errorf("stop: %v", err)
		}
		if len(f.calls) != 0 {
			t.Errorf("calls: %q", f.calls)
		}
	})
	t.Run("start, stop, restart, uninstall", func(t *testing.T) {
		f := withFakeService(t)
		s := testSystemd(t)
		if err := s.install("/opt/acron", nil); err != nil {
			t.Fatal(err)
		}
		f.calls = nil
		for _, step := range []func() error{s.start, s.restart, s.stop, s.uninstall} {
			if err := step(); err != nil {
				t.Fatal(err)
			}
		}
		want := []string{
			"systemctl --user start acron.service",
			"systemctl --user restart acron.service",
			"systemctl --user stop acron.service",
			"systemctl --user disable --now acron.service",
			"systemctl --user daemon-reload",
		}
		if !reflect.DeepEqual(f.calls, want) {
			t.Errorf("calls:\n%q\nwant:\n%q", f.calls, want)
		}
		if s.installed() {
			t.Error("the unit is left")
		}
	})
	t.Run("an error tells the output of systemctl", func(t *testing.T) {
		withFakeService(t, "systemctl --user start")
		s := testSystemd(t)
		if err := s.install("/opt/acron", nil); err != nil {
			t.Fatal(err)
		}
		if err := s.start(); err == nil || !strings.Contains(err.Error(), "systemctl --user start acron.service") || !strings.Contains(err.Error(), "no") {
			t.Errorf("start: %v", err)
		}
	})
}

// TestSystemdEndToEnd installs the systemd user unit of the daemon, starts
// it, talks to the daemon over the socket, restarts it, stops it and
// removes it, with an acron built from this package and a data directory
// of its own. It changes the units of the user, so it runs only with
// ACRON_TEST_SYSTEMD=1 (in CI).
func TestSystemdEndToEnd(t *testing.T) {
	if os.Getenv("ACRON_TEST_SYSTEMD") != "1" {
		t.Skip("set ACRON_TEST_SYSTEMD=1 to install a systemd user unit")
	}
	bin, run, home := buildForService(t)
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
	waitStatus(t, run, home)
	// Restart=always: systemd starts it again 10 seconds after it dies.
	killAndWaitRestart(t, bin, run, home)
	if out, err := run("restart"); err != nil {
		t.Fatalf("restart: %v\n%s", err, out)
	}
	waitStatus(t, run, home)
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
	if out, err := exec.Command("systemctl", "--user", "is-enabled", "acron.service").CombinedOutput(); err == nil {
		t.Errorf("the unit is enabled after uninstall: %s", out)
	}
}

// An older unit, without KillMode=process, stops the supervisors of the runs
// with the daemon: the daemon tells of it.
func TestUnitStopsRuns(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	unit := filepath.Join(dir, "systemd", "user", "acron.service")
	if unitStopsRuns(nil) {
		t.Error("no unit stops the runs")
	}
	if err := os.MkdirAll(filepath.Dir(unit), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unit, []byte("[Service]\nExecStart=acron daemon\nRestart=always\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !unitStopsRuns(nil) {
		t.Error("an older unit does not stop the runs")
	}
	if err := os.WriteFile(unit, []byte(systemdUnit("/usr/local/bin/acron", []string{"daemon"}, nil)), 0o600); err != nil {
		t.Fatal(err)
	}
	if unitStopsRuns(nil) {
		t.Error("the unit of now stops the runs")
	}
}
