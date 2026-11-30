package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLaunchdPlist(t *testing.T) {
	p := launchdPlist("acron", "/opt/a&b/acron", map[string]string{
		"PATH":       "/opt/<tools>/bin:/usr/bin",
		"ACRON_HOME": "/Users/a/.acron",
		"CTRL":       "a\x01b",
	}, "/Users/a/.acron/service.log")
	for _, want := range []string{
		"<key>Label</key>\n\t<string>acron</string>",
		"<string>/opt/a&amp;b/acron</string>\n\t\t<string>daemon</string>",
		"<key>ACRON_HOME</key>\n\t\t<string>/Users/a/.acron</string>\n\t\t<key>CTRL</key>\n\t\t<string>ab</string>\n\t\t<key>PATH</key>\n\t\t<string>/opt/&lt;tools&gt;/bin:/usr/bin</string>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<true/>",
		"<key>ThrottleInterval</key>\n\t<integer>10</integer>",
		"<key>StandardErrorPath</key>\n\t<string>/Users/a/.acron/service.log</string>",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("the plist has no %q:\n%s", want, p)
		}
	}
	if _, err := exec.LookPath("plutil"); err == nil {
		f := filepath.Join(t.TempDir(), "acron.plist")
		if err := os.WriteFile(f, []byte(p), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("plutil", "-lint", f).CombinedOutput(); err != nil {
			t.Errorf("plutil -lint: %v\n%s", err, out)
		}
	}
}

func testLaunchd(t *testing.T) *launchd {
	dir := t.TempDir()
	return &launchd{plist: filepath.Join(dir, "LaunchAgents", "acron.plist"), label: "acron", log: filepath.Join(dir, "service.log"), uid: 501}
}

func TestLaunchd(t *testing.T) {
	t.Run("start before install", func(t *testing.T) {
		f := withFakeService(t)
		l := testLaunchd(t)
		if err := l.start(); err == nil || !strings.Contains(err.Error(), "acron install") {
			t.Errorf("start: %v", err)
		}
		if len(f.calls) != 0 {
			t.Errorf("calls: %q", f.calls)
		}
	})
	t.Run("install writes the plist and does not start", func(t *testing.T) {
		f := withFakeService(t)
		l := testLaunchd(t)
		if err := l.install("/usr/local/bin/acron", map[string]string{"ACRON_HOME": "/h"}); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(l.plist)
		if err != nil || !strings.Contains(string(b), "<string>/usr/local/bin/acron</string>") {
			t.Errorf("plist: %v\n%s", err, b)
		}
		if len(f.calls) != 0 {
			t.Errorf("calls: %q", f.calls)
		}
		// Again, over the one there.
		if err := l.install("/opt/acron", nil); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(l.plist); !strings.Contains(string(b), "<string>/opt/acron</string>") {
			t.Errorf("plist not replaced:\n%s", b)
		}
	})
	t.Run("start bootstraps an agent not loaded", func(t *testing.T) {
		f := withFakeService(t, "launchctl print gui/501/acron")
		l := testLaunchd(t)
		if err := l.install("/opt/acron", nil); err != nil {
			t.Fatal(err)
		}
		if err := l.start(); err != nil {
			t.Fatal(err)
		}
		want := []string{"launchctl print gui/501", "launchctl print gui/501/acron", "launchctl bootstrap gui/501 " + l.plist}
		if !reflect.DeepEqual(f.calls, want) {
			t.Errorf("calls:\n%q\nwant:\n%q", f.calls, want)
		}
	})
	t.Run("start kickstarts a loaded agent", func(t *testing.T) {
		f := withFakeService(t)
		l := testLaunchd(t)
		if err := l.install("/opt/acron", nil); err != nil {
			t.Fatal(err)
		}
		if err := l.start(); err != nil {
			t.Fatal(err)
		}
		if last := f.calls[len(f.calls)-1]; last != "launchctl kickstart gui/501/acron" {
			t.Errorf("calls: %q", f.calls)
		}
	})
	t.Run("without a login session, the domain of the user", func(t *testing.T) {
		f := withFakeService(t, "launchctl print gui/", "launchctl print user/501/acron")
		l := testLaunchd(t)
		if err := l.install("/opt/acron", nil); err != nil {
			t.Fatal(err)
		}
		if err := l.start(); err != nil {
			t.Fatal(err)
		}
		if last := f.calls[len(f.calls)-1]; last != "launchctl bootstrap user/501 "+l.plist {
			t.Errorf("calls: %q", f.calls)
		}
	})
	t.Run("stop boots out a loaded agent only", func(t *testing.T) {
		f := withFakeService(t)
		l := testLaunchd(t)
		if err := l.stop(); err != nil {
			t.Fatal(err)
		}
		if last := f.calls[len(f.calls)-1]; last != "launchctl bootout gui/501/acron" {
			t.Errorf("calls: %q", f.calls)
		}
		f = withFakeService(t, "launchctl print gui/501/acron")
		if err := l.stop(); err != nil {
			t.Fatal(err)
		}
		for _, c := range f.calls {
			if strings.Contains(c, "bootout") {
				t.Errorf("booted out an agent not loaded: %q", f.calls)
			}
		}
	})
	t.Run("restart loads the plist again", func(t *testing.T) {
		loaded := true
		f := &fakeService{}
		oldRun, oldSleep := runService, serviceSleep
		runService = func(name string, args ...string) ([]byte, error) {
			line := name + " " + strings.Join(args, " ")
			f.calls = append(f.calls, line)
			switch {
			case line == "launchctl print gui/501/acron" && !loaded:
				return nil, errFake
			case strings.HasPrefix(line, "launchctl bootout"):
				loaded = false
			case strings.HasPrefix(line, "launchctl bootstrap"):
				loaded = true
			}
			return nil, nil
		}
		serviceSleep = func(time.Duration) {}
		t.Cleanup(func() { runService, serviceSleep = oldRun, oldSleep })
		l := testLaunchd(t)
		if err := l.install("/opt/acron", nil); err != nil {
			t.Fatal(err)
		}
		if err := l.restart(); err != nil {
			t.Fatal(err)
		}
		got := strings.Join(f.calls, "\n")
		if !strings.Contains(got, "launchctl bootout gui/501/acron") || !strings.HasSuffix(got, "launchctl bootstrap gui/501 "+l.plist) {
			t.Errorf("calls:\n%s", got)
		}
	})
	t.Run("bootstrap is tried again while launchd takes the agent out", func(t *testing.T) {
		f := withFakeService(t, "launchctl print gui/501/acron", "launchctl bootstrap")
		l := testLaunchd(t)
		if err := l.install("/opt/acron", nil); err != nil {
			t.Fatal(err)
		}
		if err := l.start(); err == nil {
			t.Error("start: no error")
		}
		n := 0
		for _, c := range f.calls {
			if strings.HasPrefix(c, "launchctl bootstrap") {
				n++
			}
		}
		if n != 10 {
			t.Errorf("tried %d times: %q", n, f.calls)
		}
	})
	t.Run("uninstall", func(t *testing.T) {
		withFakeService(t)
		l := testLaunchd(t)
		if err := l.install("/opt/acron", nil); err != nil {
			t.Fatal(err)
		}
		if err := l.uninstall(); err != nil {
			t.Fatal(err)
		}
		if l.installed() {
			t.Error("the plist is left")
		}
	})
}

// TestLaunchdEndToEnd installs the launchd agent of the daemon, starts it,
// talks to the daemon over the socket, restarts it, stops it and removes
// it, with an acron built from this package and a data directory of its
// own. It replaces the agent acron of the user, so it runs only with
// ACRON_TEST_LAUNCHD=1 (in CI).
func TestLaunchdEndToEnd(t *testing.T) {
	if os.Getenv("ACRON_TEST_LAUNCHD") != "1" {
		t.Skip("set ACRON_TEST_LAUNCHD=1 to install the launchd agent acron")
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
	userHome, _ := os.UserHomeDir()
	plist, err := os.ReadFile(filepath.Join(userHome, "Library", "LaunchAgents", "acron.plist"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plist), "<string>"+home+"</string>") {
		t.Errorf("the plist has no ACRON_HOME:\n%s", plist)
	}
	// An agent loaded the way of an older acron (launchctl load), which
	// install and restart take over.
	if out, err := exec.Command("launchctl", "load", filepath.Join(userHome, "Library", "LaunchAgents", "acron.plist")).CombinedOutput(); err != nil {
		t.Fatalf("launchctl load: %v\n%s", err, out)
	}
	waitStatus(t, run, home)
	if out, err := run("install"); err != nil {
		t.Fatalf("install over a loaded agent: %v\n%s", err, out)
	}
	if out, err := run("restart"); err != nil {
		t.Fatalf("restart of a loaded agent: %v\n%s", err, out)
	}
	waitStatus(t, run, home)
	// KeepAlive: launchd starts it again after it dies.
	killAndWaitRestart(t, bin, run, home)
	if out, err := run("stop"); err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	if out, err := run("start"); err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	waitStatus(t, run, home)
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
	if out, err := exec.Command("launchctl", "print", fmt.Sprintf("gui/%d/acron", os.Getuid())).CombinedOutput(); err == nil {
		t.Errorf("the agent is loaded after uninstall:\n%s", out)
	}
}
