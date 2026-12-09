package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/raycast"
)

// raycastApps are where Raycast may be installed; tests change them.
var raycastApps = func() []string {
	home, _ := os.UserHomeDir()
	return []string{"/Applications/Raycast.app", filepath.Join(home, "Applications", "Raycast.app")}
}

func raycastInstalled() bool {
	for _, p := range raycastApps() {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return true
		}
	}
	return false
}

// stdinTerminal tells whether the standard input is a terminal, to ask on
// (not /dev/null, which install.sh gives when it has no terminal); tests
// change it.
var stdinTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

// raycastImported tells whether Raycast has the extension of acron, which an
// update of acron imports again; tests change it.
var raycastImported = func() bool {
	home, _ := os.UserHomeDir()
	fi, err := os.Stat(filepath.Join(home, ".config", "raycast", "extensions", "acron"))
	return err == nil && fi.IsDir()
}

// importRaycast imports the extension of acron into Raycast, for the daemon
// of the data directory home; tests change it.
var importRaycast = importRaycastExtension

// cmdRaycast imports the extension of acron into Raycast, or imports it
// again (after an update of acron).
func cmdRaycast(cfg *config.Config, _ []string) error {
	if !raycastInstalled() {
		return errors.New("Raycast is not installed (/Applications/Raycast.app)")
	}
	return importRaycast(context.Background(), cfg.Home)
}

// offerRaycast asks, after acron install, whether to import the extension of
// acron into Raycast, when Raycast is installed. Not on a terminal, it tells
// how to import it.
func offerRaycast(cfg *config.Config) {
	if !raycastInstalled() {
		return
	}
	again := raycastImported()
	if !stdinTerminal() {
		if again {
			fmt.Fprintln(stdout, "Raycast has the extension of acron: import it again, for this version, with: acron raycast")
		} else {
			fmt.Fprintln(stdout, "Raycast is installed: import the extension of acron (the summary of the jobs) into it with: acron raycast")
		}
		return
	}
	q := "Raycast is installed. Import the extension of acron (the summary of the jobs) into Raycast? It needs Node.js 22 or later. [y/N] "
	if again {
		q = "Raycast has the extension of acron. Import it again, for this version? It needs Node.js 22 or later. [y/N] "
	}
	if !confirm(q) {
		fmt.Fprintln(stdout, "import it later with: acron raycast")
		return
	}
	if err := importRaycast(context.Background(), cfg.Home); err != nil {
		fmt.Fprintln(stderr, "acron: the extension was not imported into Raycast:", err)
	}
}

// raycastTimeout is how long the import may take: npm ci, which downloads
// the packages, and the build of ray develop.
const raycastTimeout = 5 * time.Minute

// importRaycastExtension imports the extension into Raycast as ray develop
// does, stopped once Raycast has it: Raycast keeps the extension built (in
// ~/.config/raycast/extensions/acron), and the sources are removed.
func importRaycastExtension(ctx context.Context, home string) error {
	bin, err := node22(os.Getenv("PATH"), nodeCandidates())
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "acron-raycast-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := extract(raycast.Files, dir); err != nil {
		return fmt.Errorf("write the extension: %w", err)
	}
	if err := setRaycastHome(filepath.Join(dir, "package.json"), home); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, raycastTimeout)
	defer cancel()
	env := append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	fmt.Fprintf(stdout, "importing the extension of acron into Raycast, with the node of %s...\n", bin)
	npm := exec.CommandContext(ctx, filepath.Join(bin, "npm"), "ci", "--no-audit", "--no-fund")
	npm.Dir, npm.Env = dir, env
	if out, err := npm.CombinedOutput(); err != nil {
		return fmt.Errorf("npm ci: %w\n%s", err, lastLines(string(out), 5))
	}
	if err := rayDevelop(ctx, dir, env); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "imported the extension of acron into Raycast: open Summary (acron) there")
	return nil
}

// setRaycastHome makes home the data directory the extension uses unless
// its preference is changed in Raycast, so that it reads the daemon of the
// acron that imported it.
func setRaycastHome(manifest, home string) error {
	b, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("read the manifest of the extension: %w", err)
	}
	prefs, _ := m["preferences"].([]any)
	set := false
	for _, p := range prefs {
		if p, ok := p.(map[string]any); ok && p["name"] == "home" {
			p["default"] = home
			set = true
		}
	}
	if !set {
		return errors.New("the manifest of the extension has no preference home")
	}
	b, err = json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(manifest, append(b, '\n'), 0o644)
}

// rayBuilt is what ray develop writes once Raycast has the extension.
const rayBuilt = "built extension successfully"

// rayDevelop runs ray develop in dir until it has built the extension and
// Raycast has taken it, then stops it with the processes it started.
func rayDevelop(ctx context.Context, dir string, env []string) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd := exec.Command(filepath.Join(dir, "node_modules", ".bin", "ray"), "develop", "--non-interactive")
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return fmt.Errorf("ray develop: %w", err)
	}
	built := make(chan bool, 1)
	var mu sync.Mutex
	var out []string
	go func() {
		s := bufio.NewScanner(r)
		ok := false
		for s.Scan() {
			mu.Lock()
			out = append(out, s.Text())
			mu.Unlock()
			if !ok && strings.Contains(s.Text(), rayBuilt) {
				ok = true
				built <- true
			}
		}
		if !ok {
			built <- false // it ended without building the extension
		}
	}()
	var ok bool
	select {
	case ok = <-built:
	case <-ctx.Done():
	}
	if ok {
		time.Sleep(2 * time.Second) // let Raycast take it
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
	if ok {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	if ctx.Err() != nil {
		return fmt.Errorf("ray develop did not build the extension in %s:\n%s", raycastTimeout, lastLines(strings.Join(out, "\n"), 5))
	}
	return fmt.Errorf("ray develop did not build the extension:\n%s", lastLines(strings.Join(out, "\n"), 5))
}

// extract writes the files of fsys under dir.
func extract(fsys fs.FS, dir string) error {
	return fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dir, filepath.FromSlash(p))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}

// nodeCandidates are the nodes to try when the one in PATH is too old or
// missing: those of nodebrew, nvm and Homebrew.
func nodeCandidates() []string {
	home, _ := os.UserHomeDir()
	var nodes []string
	for _, pattern := range []string{
		filepath.Join(home, ".nodebrew", "node", "v*", "bin", "node"),
		filepath.Join(home, ".nvm", "versions", "node", "v*", "bin", "node"),
		"/opt/homebrew/opt/node*/bin/node",
		"/usr/local/opt/node*/bin/node",
		"/opt/homebrew/bin/node",
		"/usr/local/bin/node",
	} {
		m, _ := filepath.Glob(pattern)
		nodes = append(nodes, m...)
	}
	return nodes
}

// node22 is the directory of a node of version 22 or later, with its npm:
// the one in path when it is new enough, or else the newest of the
// candidates.
func node22(path string, candidates []string) (string, error) {
	for _, d := range filepath.SplitList(path) {
		if d == "" {
			continue
		}
		n := filepath.Join(d, "node")
		if fi, err := os.Stat(n); err != nil || fi.IsDir() {
			continue
		}
		if nodeMajor(n) >= 22 {
			return d, nil
		}
		break // the node the shell runs is too old: look at the others
	}
	best, major := "", 0
	for _, n := range candidates {
		if v := nodeMajor(n); v >= 22 && v > major {
			best, major = filepath.Dir(n), v
		}
	}
	if best == "" {
		return "", errors.New("the extension of Raycast needs Node.js 22 or later, which is not found (in PATH, nodebrew, nvm or Homebrew); install it, and run: acron raycast")
	}
	return best, nil
}

// nodeMajor is the major version of the node n, or 0 when it does not tell.
func nodeMajor(n string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, n, "--version").Output()
	if err != nil {
		return 0
	}
	v := strings.TrimPrefix(strings.TrimSpace(string(out)), "v")
	major, err := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	if err != nil {
		return 0
	}
	return major
}

// lastLines is the last n lines of s.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
