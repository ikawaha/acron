package store

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestSandboxSettings(t *testing.T) {
	type settings struct {
		Sandbox struct {
			Enabled                  bool `json:"enabled"`
			AllowUnsandboxedCommands *bool
			FailIfUnavailable        bool `json:"failIfUnavailable"`
			AutoAllowBashIfSandboxed *bool
			Filesystem               struct {
				DenyRead, AllowRead, AllowWrite []string
			}
			Network struct {
				AllowedDomains []string
			}
		}
	}
	parse := func(t *testing.T, sb *Sandbox) settings {
		t.Helper()
		s, err := sb.Settings("/home/me/src/app", "/home/me")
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
		if !slices.Equal(fs.DenyRead, []string{"/home/me"}) || !slices.Equal(fs.AllowRead, []string{"/home/me/src/app"}) || !slices.Equal(fs.AllowWrite, []string{"/home/me/src/app"}) {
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
			Read:      []string{"~/.gitconfig", ".", "../lib", "/opt/data", "~"},
			Write:     []string{"out", "~/cache/"},
			Network:   []string{"api.github.com", "*.example.com"},
			AllowBash: true,
		}).Sandbox
		fs := got.Filesystem
		if want := []string{"/home/me/src/app", "/home/me/.gitconfig", "/home/me/src/lib", "/opt/data", "/home/me"}; !slices.Equal(fs.AllowRead, want) {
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
		if _, err := (&Sandbox{}).Settings("/w", ""); err == nil {
			t.Error("no error without a home directory")
		}
	})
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
