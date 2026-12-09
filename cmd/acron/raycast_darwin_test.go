package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/raycast"
)

// The tests do not see the Raycast of the machine they run on: acron
// install would ask about it, on the terminal of go test.
func init() {
	raycastApps = func() []string { return nil }
	raycastImported = func() bool { return false }
}

func TestRaycastFiles(t *testing.T) {
	b, err := fs.ReadFile(raycast.Files, "package.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Name     string `json:"name"`
		Icon     string `json:"icon"`
		Commands []struct {
			Name string `json:"name"`
		} `json:"commands"`
		Preferences []struct {
			Name string `json:"name"`
		} `json:"preferences"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "acron" || len(m.Commands) == 0 {
		t.Fatalf("manifest: %+v", m)
	}
	// Each command is a file of src, and the icon one of assets.
	for _, c := range m.Commands {
		if _, err := fs.Stat(raycast.Files, "src/"+c.Name+".tsx"); err != nil {
			t.Errorf("command %s: %v", c.Name, err)
		}
	}
	for _, f := range []string{"assets/" + m.Icon, "package-lock.json", "tsconfig.json", "LICENSE"} {
		if _, err := fs.Stat(raycast.Files, f); err != nil {
			t.Error(err)
		}
	}
	if _, err := fs.Stat(raycast.Files, "node_modules"); err == nil {
		t.Error("node_modules is embedded")
	}
}

func TestSetRaycastHome(t *testing.T) {
	dir := t.TempDir()
	if err := extract(raycast.Files, dir); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "package.json")
	home := "/Users/someone/acron home"
	if err := setRaycastHome(manifest, home); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Name        string `json:"name"`
		Preferences []struct {
			Name    string `json:"name"`
			Default string `json:"default"`
		} `json:"preferences"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "acron" || len(m.Preferences) != 1 || m.Preferences[0].Name != "home" || m.Preferences[0].Default != home {
		t.Errorf("manifest: %+v", m)
	}
	if err := setRaycastHome(filepath.Join(dir, "tsconfig.json"), home); err == nil {
		t.Error("a manifest without the preference: no error")
	}
}

// fakeNode writes a node in dir that tells the version v.
func fakeNode(t *testing.T, dir, v string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	n := filepath.Join(dir, "node")
	if err := os.WriteFile(n, []byte("#!/bin/sh\necho "+v+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNode22(t *testing.T) {
	tmp := t.TempDir()
	old := fakeNode(t, filepath.Join(tmp, "old"), "v20.14.0")
	newer := fakeNode(t, filepath.Join(tmp, "new"), "v22.17.0")
	newest := fakeNode(t, filepath.Join(tmp, "newest"), "v24.1.0")
	broken := filepath.Join(tmp, "broken", "node") // not there
	for _, c := range []struct {
		name, path string
		candidates []string
		want       string
	}{
		{"the one in PATH", filepath.Dir(newer), []string{newest}, filepath.Dir(newer)},
		{"PATH too old: the newest of the others", filepath.Dir(old) + ":" + filepath.Dir(newer), []string{old, newer, newest}, filepath.Dir(newest)},
		{"none in PATH", filepath.Join(tmp, "empty"), []string{broken, newer}, filepath.Dir(newer)},
		{"none new enough", filepath.Dir(old), []string{old, broken}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := node22(c.path, c.candidates)
			if c.want == "" {
				if err == nil || !strings.Contains(err.Error(), "Node.js 22") {
					t.Errorf("got %q, %v; want the error", got, err)
				}
				return
			}
			if err != nil || got != c.want {
				t.Errorf("got %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

func TestOfferRaycast(t *testing.T) {
	apps := t.TempDir()
	setup := func(t *testing.T, installed, terminal bool, answer string) (*bytes.Buffer, *[]string) {
		oldApps, oldTerm, oldImport, oldOut, oldIn := raycastApps, stdinTerminal, importRaycast, stdout, os.Stdin
		oldImported := raycastImported
		t.Cleanup(func() {
			raycastApps, stdinTerminal, importRaycast, stdout, os.Stdin = oldApps, oldTerm, oldImport, oldOut, oldIn
			raycastImported = oldImported
		})
		app := filepath.Join(apps, "Raycast.app")
		if installed {
			if err := os.MkdirAll(app, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		raycastApps = func() []string { return []string{filepath.Join(apps, "None.app"), app} }
		stdinTerminal = func() bool { return terminal }
		var imported []string
		importRaycast = func(_ context.Context, home string) error { imported = append(imported, home); return nil }
		var out bytes.Buffer
		stdout = &out
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		w.WriteString(answer)
		w.Close()
		os.Stdin = r
		t.Cleanup(func() { r.Close() })
		return &out, &imported
	}
	cfg := &config.Config{Home: "/home/of/acron"}

	t.Run("no Raycast", func(t *testing.T) {
		out, imported := setup(t, false, true, "y\n")
		offerRaycast(cfg)
		if out.Len() != 0 || len(*imported) != 0 {
			t.Errorf("out %q, imported %q", out, *imported)
		}
		if err := cmdRaycast(cfg, nil); err == nil || !strings.Contains(err.Error(), "not installed") {
			t.Errorf("acron raycast: %v", err)
		}
	})
	t.Run("not on a terminal", func(t *testing.T) {
		out, imported := setup(t, true, false, "y\n")
		offerRaycast(cfg)
		if !strings.Contains(out.String(), "acron raycast") || len(*imported) != 0 {
			t.Errorf("out %q, imported %q", out, *imported)
		}
	})
	t.Run("yes", func(t *testing.T) {
		out, imported := setup(t, true, true, "y\n")
		offerRaycast(cfg)
		if !strings.Contains(out.String(), "[y/N]") || len(*imported) != 1 || (*imported)[0] != cfg.Home {
			t.Errorf("out %q, imported %q", out, *imported)
		}
	})
	t.Run("no", func(t *testing.T) {
		out, imported := setup(t, true, true, "\n")
		offerRaycast(cfg)
		if !strings.Contains(out.String(), "later with: acron raycast") || len(*imported) != 0 {
			t.Errorf("out %q, imported %q", out, *imported)
		}
	})
	t.Run("imported before", func(t *testing.T) {
		out, imported := setup(t, true, true, "y\n")
		raycastImported = func() bool { return true }
		offerRaycast(cfg)
		if !strings.Contains(out.String(), "Import it again") || len(*imported) != 1 {
			t.Errorf("out %q, imported %q", out, *imported)
		}
		out, _ = setup(t, true, false, "")
		raycastImported = func() bool { return true }
		offerRaycast(cfg)
		if !strings.Contains(out.String(), "import it again, for this version, with: acron raycast") {
			t.Errorf("out %q", out)
		}
	})
	t.Run("acron raycast", func(t *testing.T) {
		_, imported := setup(t, true, false, "")
		if err := cmdRaycast(cfg, nil); err != nil || len(*imported) != 1 || (*imported)[0] != cfg.Home {
			t.Errorf("err %v, imported %q", err, *imported)
		}
	})
}

func TestLastLines(t *testing.T) {
	if got := lastLines("a\nb\nc\nd\n", 2); got != "c\nd" {
		t.Errorf("got %q", got)
	}
	if got := lastLines("a", 5); got != "a" {
		t.Errorf("got %q", got)
	}
}
