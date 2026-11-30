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
	t.Run("stop boots out a loaded agent only, and waits until it is gone", func(t *testing.T) {
		f := withFakeLaunchd(t, true, 3)
		l := testLaunchd(t)
		if err := l.stop(); err != nil {
			t.Fatal(err)
		}
		if f.loaded || f.count("launchctl bootout gui/501/acron") != 1 || f.count("launchctl print gui/501/acron") < 5 {
			t.Errorf("loaded %v, calls %q", f.loaded, f.calls)
		}
		f = withFakeLaunchd(t, false, 0)
		if err := l.stop(); err != nil {
			t.Fatal(err)
		}
		if f.count("launchctl bootout gui/501/acron") != 0 {
			t.Errorf("booted out an agent not loaded: %q", f.calls)
		}
	})
	t.Run("stop gives up on an agent that does not go", func(t *testing.T) {
		withFakeLaunchd(t, true, -1)
		l := testLaunchd(t)
		if err := l.stop(); err == nil || !strings.Contains(err.Error(), "still has the agent") {
			t.Errorf("stop: %v", err)
		}
	})
	t.Run("restart after a slow stop starts the agent again", func(t *testing.T) {
		// The daemon stops its runs first: launchd keeps the agent a while
		// after the bootout, and refuses a bootstrap until it is gone.
		f := withFakeLaunchd(t, true, 5)
		l := testLaunchd(t)
		if err := l.install("/opt/acron", nil); err != nil {
			t.Fatal(err)
		}
		if err := l.restart(); err != nil {
			t.Fatal(err)
		}
		if !f.loaded || f.count("launchctl bootstrap gui/501 "+l.plist) != 1 {
			t.Errorf("loaded %v, calls:\n%s", f.loaded, strings.Join(f.calls, "\n"))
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
		withFakeLaunchd(t, true, 1)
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
	// A daemon that takes a while to stop (a run that ignores SIGTERM):
	// restart waits until launchd has taken the agent out, then loads it.
	startSlowRun(t, run)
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

// fakeLaunchd is launchctl with an agent that launchd has (loaded), or not:
// after a bootout it keeps it for leave more prints (forever for -1), and
// refuses a bootstrap while it has it.
type fakeLaunchd struct {
	calls   []string
	loaded  bool
	leaving int
	leave   int
}

func (f *fakeLaunchd) count(line string) int {
	n := 0
	for _, c := range f.calls {
		if c == line {
			n++
		}
	}
	return n
}

func (f *fakeLaunchd) run(name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, line)
	switch {
	case line == "launchctl print gui/501":
		return nil, nil
	case strings.HasPrefix(line, "launchctl print gui/501/"):
		if f.loaded && f.leaving > 0 {
			f.leaving--
			if f.leaving == 0 {
				f.loaded = false
			}
			return nil, nil
		}
		if !f.loaded {
			return []byte("Could not find service"), errFake
		}
		return nil, nil
	case strings.HasPrefix(line, "launchctl bootout"):
		if f.leave < 0 {
			f.leaving = -1
		} else if f.leave == 0 {
			f.loaded = false
		} else {
			f.leaving = f.leave
		}
		return nil, nil
	case strings.HasPrefix(line, "launchctl bootstrap"):
		if f.loaded {
			return []byte("Bootstrap failed: 5: Input/output error"), errFake
		}
		f.loaded = true
		return nil, nil
	}
	return nil, nil
}

func withFakeLaunchd(t *testing.T, loaded bool, leave int) *fakeLaunchd {
	t.Helper()
	f := &fakeLaunchd{loaded: loaded, leave: leave}
	oldRun, oldSleep := runService, serviceSleep
	runService, serviceSleep = f.run, func(time.Duration) {}
	t.Cleanup(func() { runService, serviceSleep = oldRun, oldSleep })
	return f
}
