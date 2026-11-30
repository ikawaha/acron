package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Sandbox is the sandbox of Claude Code that a prompt job runs the commands
// of its Bash tool in (the settings sandbox of claude). They read the home
// directory only in the workdir, Read and Write, write only in the workdir
// and Write (and the temporary directories Claude Code adds), never reach
// the places of the Guard, and connect only to the hosts of Network.
// Claude itself, its other tools and the MCP servers are outside it.
type Sandbox struct {
	// Read are the places under the home directory that the commands may
	// read besides the workdir; the rest of the home directory they cannot.
	Read []string `json:"read,omitempty"`
	// Write are the places the commands may write besides the workdir.
	Write []string `json:"write,omitempty"`
	// Network are the hosts the commands may connect to, such as
	// api.github.com or *.example.com; none for no host.
	Network []string `json:"network,omitempty"`
	// AllowBash lets the Bash tool run any command without asking, in the
	// sandbox, as if allowed_tools allowed Bash.
	AllowBash bool `json:"allow_bash,omitempty"`
}

// Clone returns a copy of the sandbox; nil for nil.
func (s *Sandbox) Clone() *Sandbox {
	if s == nil {
		return nil
	}
	return &Sandbox{Read: slices.Clone(s.Read), Write: slices.Clone(s.Write), Network: slices.Clone(s.Network), AllowBash: s.AllowBash}
}

var hostRE = regexp.MustCompile(`^(\*\.)?[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)

// Valid checks the places and the hosts of the sandbox. A place is an
// absolute path, ~/... for a place under the home directory, or a path
// relative to the workdir (~ alone is the whole home directory, which Check
// does not let a sandbox open); a host is a name such as api.github.com, or
// *.example.com for the names under example.com.
func (s *Sandbox) Valid() error {
	if s == nil {
		return nil
	}
	for _, f := range []struct {
		name   string
		places []string
	}{{"sandbox.read", s.Read}, {"sandbox.write", s.Write}} {
		for _, p := range f.places {
			if strings.TrimSpace(p) == "" || strings.ContainsFunc(p, unicode.IsControl) {
				return fmt.Errorf("%s %q: give a path, such as ., ~/.gitconfig or /opt/data", f.name, p)
			}
			if strings.HasPrefix(p, "~") && p != "~" && !strings.HasPrefix(p, "~/") {
				return fmt.Errorf("%s %q: ~ stands only for the home directory of acron, as ~/...", f.name, p)
			}
		}
	}
	for _, h := range s.Network {
		if !hostRE.MatchString(h) {
			return fmt.Errorf("sandbox.network %q: give a host name, such as api.github.com or *.example.com", h)
		}
	}
	return nil
}

// Guard is what the sandbox keeps the commands away from, whatever places
// a job gives: the home directory as a whole, the data directory of acron
// (its token, its socket, and the job files, which could add a job without
// a sandbox) and the settings of Claude Code (which could widen the sandbox
// of the next runs, and may hold its credentials).
type Guard struct {
	Home   string   // the home directory
	Data   string   // the data directory of acron
	Claude []string // the directories and files of the settings of Claude Code
}

// DefaultGuard is the guard of this process: the home directory, ACRON_HOME
// (~/.acron without it) and CLAUDE_CONFIG_DIR with ~/.claude and
// ~/.claude.json.
func DefaultGuard() (Guard, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return Guard{}, errors.New("sandbox: the home directory is not known")
	}
	data := os.Getenv("ACRON_HOME")
	if data == "" {
		data = filepath.Join(home, ".acron")
	}
	if data, err = filepath.Abs(data); err != nil {
		return Guard{}, fmt.Errorf("sandbox: ACRON_HOME: %w", err)
	}
	claude := []string{filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json")}
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		if dir, err = filepath.Abs(dir); err == nil {
			claude = append(claude, dir)
		}
	}
	return Guard{Home: home, Data: data, Claude: claude}, nil
}

// place resolves a place of the sandbox: ~ to the home directory, a
// relative path from the workdir.
func place(p, workdir, home string) string {
	switch {
	case p == "~":
		p = home
	case strings.HasPrefix(p, "~/"):
		p = filepath.Join(home, p[2:])
	case !filepath.IsAbs(p):
		p = filepath.Join(workdir, p)
	}
	return filepath.Clean(p)
}

// realPath is p with the symbolic links of the part of it that exists
// resolved, as the sandbox sees it (on macOS, /tmp is /private/tmp).
func realPath(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest)
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// within tells whether p is dir or under it.
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && !filepath.IsAbs(rel) && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Check checks the places of the sandbox, and the workdir the commands read
// and write, against the guard: none may hold the whole home directory, nor
// be or hold the data directory of acron or the settings of Claude Code, nor
// be in them. Symbolic links are followed where the places exist.
func (s *Sandbox) Check(workdir string, g Guard) error {
	if err := s.Valid(); err != nil {
		return err
	}
	if g.Home == "" {
		return errors.New("sandbox: the home directory is not known")
	}
	type named struct{ name, path string }
	places := []named{{fmt.Sprintf("workdir %q", workdir), workdir}}
	for _, f := range []struct {
		name   string
		places []string
	}{{"sandbox.read", s.Read}, {"sandbox.write", s.Write}} {
		for _, p := range f.places {
			places = append(places, named{fmt.Sprintf("%s %q", f.name, p), place(p, workdir, g.Home)})
		}
	}
	home := realPath(g.Home)
	for _, pl := range places {
		p := realPath(pl.path)
		if within(home, p) {
			return fmt.Errorf("%s: a sandbox cannot open the whole home directory; give the places under it that the job needs", pl.name)
		}
		for _, q := range append([]string{g.Data}, g.Claude...) {
			if q == "" {
				continue
			}
			if q = realPath(q); within(p, q) || within(q, p) {
				return fmt.Errorf("%s: a sandbox keeps the commands away from %s (the data of acron or the settings of Claude Code)", pl.name, q)
			}
		}
	}
	return nil
}

// Settings returns the settings of claude (for --settings) that run the job
// in the sandbox, after Check. The commands cannot read the home directory
// but the workdir and the places of Read and Write, nor the places of the
// guard; they write only in the workdir and the places of Write. A command
// cannot leave the sandbox, and claude fails rather than run without it.
func (s *Sandbox) Settings(workdir string, g Guard) (string, error) {
	if err := s.Check(workdir, g); err != nil {
		return "", err
	}
	add := func(out []string, places ...string) []string {
		for _, p := range places {
			if p = place(p, workdir, g.Home); !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
		return out
	}
	// The places denied go both as they are given and with their symbolic
	// links resolved, which the sandbox of macOS sees (/tmp is /private/tmp),
	// whether Claude Code resolves them or not.
	guarded := func(places ...string) []string {
		var out []string
		for _, p := range places {
			out = add(out, p, realPath(p))
		}
		return out
	}
	deny := guarded(append([]string{g.Home, g.Data}, g.Claude...)...)
	// Check keeps the places of the job away from the data of acron and the
	// settings of Claude Code, but not the temporary directories Claude Code
	// lets the commands write, which may hold them (an ACRON_HOME under
	// /tmp): denyWrite wins over those.
	denyWrite := guarded(append([]string{g.Data}, g.Claude...)...)
	// The places allowed go only as they are: Claude Code resolves their
	// links (a workdir under /tmp is written), and a place left out would
	// only close the sandbox more.
	write := add([]string{filepath.Clean(workdir)}, s.Write...)
	// A place written is read too: a cache, for one.
	read := add(add([]string{filepath.Clean(workdir)}, s.Read...), s.Write...)
	type filesystem struct {
		DenyRead   []string `json:"denyRead"`
		DenyWrite  []string `json:"denyWrite"`
		AllowRead  []string `json:"allowRead"`
		AllowWrite []string `json:"allowWrite"`
	}
	type network struct {
		AllowedDomains []string `json:"allowedDomains"`
	}
	type sandbox struct {
		Enabled                  bool       `json:"enabled"`
		AllowUnsandboxedCommands bool       `json:"allowUnsandboxedCommands"`
		FailIfUnavailable        bool       `json:"failIfUnavailable"`
		AutoAllowBashIfSandboxed bool       `json:"autoAllowBashIfSandboxed"`
		Filesystem               filesystem `json:"filesystem"`
		Network                  network    `json:"network"`
	}
	b, err := json.Marshal(struct {
		Sandbox sandbox `json:"sandbox"`
	}{sandbox{
		Enabled:                  true,
		AllowUnsandboxedCommands: false,
		FailIfUnavailable:        true,
		AutoAllowBashIfSandboxed: s.AllowBash,
		Filesystem: filesystem{
			DenyRead:   deny,
			DenyWrite:  denyWrite,
			AllowRead:  read,
			AllowWrite: write,
		},
		Network: network{AllowedDomains: append([]string{}, s.Network...)},
	}})
	return string(b), err
}
