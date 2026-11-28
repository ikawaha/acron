package config

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestJobEnv(t *testing.T) {
	read := func(t *testing.T, yaml string) (JobEnv, error) {
		t.Helper()
		c := &Config{Home: t.TempDir()}
		if yaml != "" {
			if err := os.WriteFile(filepath.Join(c.Home, "config.yaml"), []byte(yaml), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return c.JobEnv()
	}
	environ := []string{"PATH=/bin", "HOME=/h", "LC_ALL=C", "GH_TOKEN=secret", "AWS_KEY=k", "AWS_SECRET=s", "CLAUDE_CONFIG_DIR=/c", "OTHER=x", "gh_token=lower"}

	e, err := read(t, "")
	if err != nil || e.InheritAll || len(e.Pass) != 0 {
		t.Fatalf("no file: %+v, %v", e, err)
	}
	pass, dropped := e.Filter(environ)
	if want := []string{"PATH=/bin", "HOME=/h", "LC_ALL=C", "CLAUDE_CONFIG_DIR=/c"}; !slices.Equal(pass, want) {
		t.Errorf("default: pass %q, want %q", pass, want)
	}
	if want := []string{"GH_TOKEN", "AWS_KEY", "AWS_SECRET", "OTHER", "gh_token"}; !slices.Equal(dropped, want) {
		t.Errorf("default: dropped %q, want %q", dropped, want)
	}

	e, err = read(t, "env:\n  pass: [GH_TOKEN, AWS_*]\n")
	if err != nil {
		t.Fatal(err)
	}
	pass, dropped = e.Filter(environ)
	want := []string{"GH_TOKEN=secret", "AWS_KEY=k", "AWS_SECRET=s"}
	for _, w := range want {
		if !slices.Contains(pass, w) {
			t.Errorf("pass: %q lacks %q", pass, w)
		}
	}
	// Names are case sensitive but on Windows.
	if got := slices.Contains(pass, "gh_token=lower"); got != (runtime.GOOS == "windows") {
		t.Errorf("gh_token passed: %v", got)
	}
	if !slices.Contains(dropped, "OTHER") {
		t.Errorf("dropped %q", dropped)
	}

	e, err = read(t, "env:\n  inherit_all: true\n")
	if err != nil {
		t.Fatal(err)
	}
	if pass, dropped = e.Filter(environ); !slices.Equal(pass, environ) || dropped != nil {
		t.Errorf("inherit_all: %q, %q", pass, dropped)
	}

	for _, bad := range []string{"env:\n  pass: [\"A=B\"]\n", "env:\n  pass: [\"*\"]\n", "env:\n  pass: [\"\"]\n", "env:\n  pass: [\"A*B\"]\n"} {
		if _, err := read(t, bad); err == nil || !strings.Contains(err.Error(), "env.pass") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
