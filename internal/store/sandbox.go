package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Sandbox is the sandbox of Claude Code that a prompt job runs the commands
// of its Bash tool in (the settings sandbox of claude). They read the home
// directory only in the workdir and Read, write only in the workdir and
// Write (and the temporary directories Claude Code adds), and connect only
// to the hosts of Network. Claude itself, its other tools and the MCP
// servers are outside it.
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
// absolute path, ~ or ~/... for the home directory, or a path relative to
// the workdir; a host is a name such as api.github.com, or *.example.com
// for the names under example.com.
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
				return fmt.Errorf("%s %q: ~ stands only for the home directory of acron, as ~ or ~/...", f.name, p)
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

// Settings returns the settings of claude (for --settings) that run the job
// in the sandbox: with the workdir and the home directory, to which the
// places are resolved. A command cannot leave the sandbox, and claude fails
// rather than run without it.
func (s *Sandbox) Settings(workdir, home string) (string, error) {
	if err := s.Valid(); err != nil {
		return "", err
	}
	if home == "" {
		return "", errors.New("sandbox: the home directory is not known")
	}
	resolve := func(places []string) []string {
		out := []string{filepath.Clean(workdir)}
		for _, p := range places {
			switch {
			case p == "~":
				p = home
			case strings.HasPrefix(p, "~/"):
				p = filepath.Join(home, p[2:])
			case !filepath.IsAbs(p):
				p = filepath.Join(workdir, p)
			}
			if p = filepath.Clean(p); !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
		return out
	}
	type filesystem struct {
		DenyRead   []string `json:"denyRead"`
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
			DenyRead:   []string{filepath.Clean(home)},
			AllowRead:  resolve(s.Read),
			AllowWrite: resolve(s.Write),
		},
		Network: network{AllowedDomains: append([]string{}, s.Network...)},
	}})
	return string(b), err
}
