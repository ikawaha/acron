// Package config resolves acron's data directory, listen address and access token.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ikawaha/acron/internal/localsock"
)

// DefaultAddr is the address the daemon listens on unless ACRON_ADDR says otherwise.
const DefaultAddr = "127.0.0.1:7319"

// Config holds the paths and settings shared by the daemon and the CLI.
type Config struct {
	Home string // data directory
	Addr string // listen address of the daemon
}

// DefaultHome is the data directory without ACRON_HOME: ~/.acron.
func DefaultHome() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(h, ".acron"), nil
}

// Load resolves the configuration from the environment.
//
//	ACRON_HOME  data directory (default: ~/.acron)
//	ACRON_ADDR  listen address (default: 127.0.0.1:7319)
func Load() (*Config, error) {
	home := os.Getenv("ACRON_HOME")
	if home == "" {
		var err error
		if home, err = DefaultHome(); err != nil {
			return nil, err
		}
	}
	addr := os.Getenv("ACRON_ADDR")
	if addr == "" {
		addr = DefaultAddr
	}
	return &Config{Home: home, Addr: addr}, nil
}

// envLang tells the language that ACRON_LANG sets, ja or en; "" when it
// sets none.
func envLang() string {
	if v := strings.ToLower(os.Getenv("ACRON_LANG")); v == "ja" || v == "en" {
		return v
	}
	return ""
}

// localeLang tells the language of the locale (LC_ALL, LC_MESSAGES, LANG):
// ja for Japanese, en for any other or none.
func localeLang() string {
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" {
			if strings.HasPrefix(strings.ToLower(v), "ja") {
				return "ja"
			}
			return "en"
		}
	}
	return "en"
}

// DBPath is the SQLite database file.
func (c *Config) DBPath() string { return filepath.Join(c.Home, "acron.db") }

// JobsDir is the directory of the job files, one YAML file per job.
func (c *Config) JobsDir() string { return filepath.Join(c.Home, "jobs") }

// GroupsDir is the directory of the group files, one YAML file per group.
func (c *Config) GroupsDir() string { return filepath.Join(c.Home, "groups") }

// LogDir is the directory holding the output of each run.
func (c *Config) LogDir() string { return filepath.Join(c.Home, "logs") }

// TokenPath is the file holding the access token.
func (c *Config) TokenPath() string { return filepath.Join(c.Home, "token") }

// SocketPath is the Unix domain socket by which the CLI and the MCP relay
// talk to the daemon (but on Windows, where they use Addr with the token).
func (c *Config) SocketPath() string { return filepath.Join(c.Home, localsock.Name) }

// BaseURL is the URL of the daemon.
func (c *Config) BaseURL() string { return "http://" + c.Addr }

// EnsureDirs creates the data directories.
func (c *Config) EnsureDirs() error {
	for _, d := range []string{c.Home, c.JobsDir(), c.GroupsDir(), c.LogDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// Token reads the access token.
func (c *Config) Token() (string, error) {
	b, err := os.ReadFile(c.TokenPath())
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// EnsureToken reads the access token, creating one when there is none yet.
func (c *Config) EnsureToken() (string, error) {
	t, err := c.Token()
	if err == nil && t != "" {
		return t, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := c.EnsureDirs(); err != nil {
		return "", err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	t = hex.EncodeToString(b)
	if err := os.WriteFile(c.TokenPath(), []byte(t+"\n"), 0o600); err != nil {
		return "", err
	}
	return t, nil
}
