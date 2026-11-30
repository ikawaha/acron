package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// guard is the guard of the tests: a home directory of /home/me.
var guard = Guard{Home: "/home/me", Data: "/home/me/.acron", Claude: []string{"/home/me/.claude", "/home/me/.claude.json"}}

func TestSandboxSettings(t *testing.T) {
	skipWindows(t)
	type settings struct {
		Sandbox struct {
			Enabled                  bool `json:"enabled"`
			AllowUnsandboxedCommands *bool
			FailIfUnavailable        bool `json:"failIfUnavailable"`
			AutoAllowBashIfSandboxed *bool
			Filesystem               struct {
				DenyRead, DenyWrite, AllowRead, AllowWrite []string
			}
			Network struct {
				AllowedDomains []string
			}
		}
	}
	parse := func(t *testing.T, sb *Sandbox) settings {
		t.Helper()
		s, err := sb.Settings("/home/me/src/app", guard)
		if err != nil {
			t.Fatal(err)
		}
		var got settings
		if err := json.Unmarshal([]byte(s), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	t.Run("defaults", func(t *testing.T) {
		got := parse(t, &Sandbox{}).Sandbox
		// Always on, never left for a command to run outside, and never run
		// without it.
		if !got.Enabled || got.AllowUnsandboxedCommands == nil || *got.AllowUnsandboxedCommands || !got.FailIfUnavailable {
			t.Errorf("sandbox = %+v", got)
		}
		if got.AutoAllowBashIfSandboxed == nil || *got.AutoAllowBashIfSandboxed {
			t.Errorf("autoAllowBashIfSandboxed = %v, want false", got.AutoAllowBashIfSandboxed)
		}
		fs := got.Filesystem
		// The home directory, the data of acron and the settings of Claude
		// Code, which a place under the home directory could open again.
		// Never written either, even in the temporary directories that
		// Claude Code adds, which may hold them.
		if !slices.Equal(fs.DenyWrite, []string{"/home/me/.acron", "/home/me/.claude", "/home/me/.claude.json"}) {
			t.Errorf("denyWrite = %v", fs.DenyWrite)
		}
		if !slices.Equal(fs.DenyRead, []string{"/home/me", "/home/me/.acron", "/home/me/.claude", "/home/me/.claude.json"}) || !slices.Equal(fs.AllowRead, []string{"/home/me/src/app"}) || !slices.Equal(fs.AllowWrite, []string{"/home/me/src/app"}) {
			t.Errorf("filesystem = %+v", fs)
		}
		// No host: an empty list, not one left out, which Claude Code might
		// read as no limit.
		if got.Network.AllowedDomains == nil || len(got.Network.AllowedDomains) != 0 {
			t.Errorf("allowedDomains = %#v", got.Network.AllowedDomains)
		}
	})

	t.Run("places and hosts", func(t *testing.T) {
		got := parse(t, &Sandbox{
			Read:      []string{"~/.gitconfig", ".", "../lib", "/opt/data"},
			Write:     []string{"out", "~/cache/"},
			Network:   []string{"api.github.com", "*.example.com"},
			AllowBash: true,
		}).Sandbox
		fs := got.Filesystem
		// The places written are read too.
		if want := []string{"/home/me/src/app", "/home/me/.gitconfig", "/home/me/src/lib", "/opt/data", "/home/me/src/app/out", "/home/me/cache"}; !slices.Equal(fs.AllowRead, want) {
			t.Errorf("allowRead = %v, want %v", fs.AllowRead, want)
		}
		if want := []string{"/home/me/src/app", "/home/me/src/app/out", "/home/me/cache"}; !slices.Equal(fs.AllowWrite, want) {
			t.Errorf("allowWrite = %v, want %v", fs.AllowWrite, want)
		}
		if !slices.Equal(got.Network.AllowedDomains, []string{"api.github.com", "*.example.com"}) {
			t.Errorf("allowedDomains = %v", got.Network.AllowedDomains)
		}
		if got.AutoAllowBashIfSandboxed == nil || !*got.AutoAllowBashIfSandboxed {
			t.Errorf("autoAllowBashIfSandboxed = %v, want true", got.AutoAllowBashIfSandboxed)
		}
	})

	t.Run("no home", func(t *testing.T) {
		if _, err := (&Sandbox{}).Settings("/w", Guard{}); err == nil {
			t.Error("no error without a home directory")
		}
	})
}

func TestSandboxCheck(t *testing.T) {
	skipWindows(t)
	outside := guard
	outside.Data = "/opt/acron"
	for _, tc := range []struct {
		g       Guard
		workdir string
		sb      *Sandbox
		want    string // part of the error; empty for none
	}{
		{guard, "/home/me/src/app", &Sandbox{Read: []string{"~/.gitconfig", "~/sdk"}, Write: []string{"~/Library/Caches/go-build", "out"}}, ""},
		{guard, "/tmp/review", &Sandbox{}, ""},
		// The whole home directory.
		{guard, "/home/me", &Sandbox{}, "whole home"},
		{guard, "/home", &Sandbox{}, "whole home"},
		{guard, "/", &Sandbox{}, "whole home"},
		{guard, "/home/me/src/app", &Sandbox{Read: []string{"~"}}, "whole home"},
		{guard, "/home/me/src/app", &Sandbox{Write: []string{"../../.."}}, "whole home"},
		// The data of acron, and the settings of Claude Code.
		{guard, "/home/me/.acron/jobs", &Sandbox{}, "/home/me/.acron"},
		{guard, "/home/me/src/app", &Sandbox{Write: []string{"~/.acron/jobs"}}, "/home/me/.acron"},
		{guard, "/home/me/src/app", &Sandbox{Read: []string{"~/.acron/token"}}, "/home/me/.acron"},
		{guard, "/home/me/src/app", &Sandbox{Write: []string{"~/.claude"}}, "/home/me/.claude"},
		{guard, "/home/me/src/app", &Sandbox{Write: []string{"~/.claude.json"}}, "/home/me/.claude.json"},
		{guard, "/home/me/src/app", &Sandbox{Read: []string{"~/.claude/settings.json"}}, "/home/me/.claude"},
		{outside, "/home/me/src/app", &Sandbox{Read: []string{"/opt"}}, "/opt/acron"},
		{outside, "/opt/acron", &Sandbox{}, "/opt/acron"},
		{outside, "/home/me/src/app", &Sandbox{Read: []string{"/opt/data"}}, ""},
		// Not valid at all.
		{guard, "/home/me/src/app", &Sandbox{Network: []string{"*"}}, "sandbox.network"},
	} {
		err := tc.sb.Check(tc.workdir, tc.g)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s %+v: err = %v, want %q", tc.workdir, tc.sb, err, tc.want)
		}
	}

	// A symbolic link to the data of acron is the data of acron.
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(data, filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	g := Guard{Home: "/home/me", Data: data}
	if err := (&Sandbox{Write: []string{filepath.Join(dir, "link", "jobs")}}).Check("/home/me/src/app", g); err == nil {
		t.Error("a link to the data of acron is not caught")
	}
}

func TestDefaultGuard(t *testing.T) {
	skipWindows(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ACRON_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	g, err := DefaultGuard()
	if err != nil {
		t.Fatal(err)
	}
	if g.Home != home || g.Data != filepath.Join(home, ".acron") || !slices.Equal(g.Claude, []string{filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json")}) {
		t.Errorf("guard = %+v", g)
	}
	t.Setenv("ACRON_HOME", "/opt/acron")
	t.Setenv("CLAUDE_CONFIG_DIR", "/opt/claude")
	if g, err = DefaultGuard(); err != nil || g.Data != filepath.Clean("/opt/acron") || !slices.Contains(g.Claude, filepath.Clean("/opt/claude")) {
		t.Errorf("guard = %+v, %v", g, err)
	}
}

func TestSandboxValid(t *testing.T) {
	for _, tc := range []struct {
		sb   *Sandbox
		want string // part of the error; empty for none
	}{
		{nil, ""},
		{&Sandbox{}, ""},
		{&Sandbox{Read: []string{"~", "~/.ssh/known_hosts", "rel", "/abs"}, Network: []string{"localhost", "api.github.com", "*.example.com"}}, ""},
		{&Sandbox{Read: []string{""}}, "sandbox.read"},
		{&Sandbox{Write: []string{" "}}, "sandbox.write"},
		{&Sandbox{Read: []string{"~root/x"}}, "home directory"},
		{&Sandbox{Write: []string{"a\nb"}}, "sandbox.write"},
		{&Sandbox{Network: []string{"https://api.github.com"}}, "sandbox.network"},
		{&Sandbox{Network: []string{"api.github.com:443"}}, "sandbox.network"},
		{&Sandbox{Network: []string{"*"}}, "sandbox.network"},
		{&Sandbox{Network: []string{""}}, "sandbox.network"},
	} {
		err := tc.sb.Valid()
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%+v: err = %v, want %q", tc.sb, err, tc.want)
		}
	}
}

// A run again or a rerun runs in the sandbox the job had when the run
// started.
func TestInputSandbox(t *testing.T) {
	j := &Job{Kind: KindPrompt, Prompt: "hi", Workdir: "/w", Sandbox: &Sandbox{Read: []string{"~/.gitconfig"}, AllowBash: true}}
	in := InputOf(j)
	j.Sandbox.Read[0] = "changed"
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var back Input
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	got := back.With(&Job{Kind: KindPrompt})
	if got.Sandbox == nil || !slices.Equal(got.Sandbox.Read, []string{"~/.gitconfig"}) || !got.Sandbox.AllowBash {
		t.Errorf("sandbox = %+v", got.Sandbox)
	}
	if got := InputOf(&Job{Kind: KindPrompt}); got.Sandbox != nil || strings.Contains(mustJSON(t, got), "sandbox") {
		t.Errorf("a job without a sandbox: %+v", got)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// skipWindows skips a test of the places of the sandbox, which are paths of
// Unix: Claude Code has no sandbox on Windows.
func skipWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Claude Code has no sandbox on Windows")
	}
}
