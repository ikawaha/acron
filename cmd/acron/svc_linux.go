package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ikawaha/acron/internal/config"
)

// systemd is the systemd user unit of the daemon on Linux:
// $XDG_CONFIG_HOME/systemd/user/acron.service (~/.config by default),
// managed with systemctl --user.
type systemd struct {
	unit string // the path of the unit file
	name string // the name of the unit
}

// unitStopsRuns tells whether the systemd unit of the daemon is one of an
// older acron, without KillMode=process: a stop or a restart of it stops the
// supervisors of the runs going on with the daemon.
func unitStopsRuns(cfg *config.Config) bool {
	m, err := newServiceManager(cfg)
	if err != nil {
		return false
	}
	b, err := os.ReadFile(m.(*systemd).unit)
	return err == nil && !strings.Contains(string(b), "\nKillMode=process\n")
}

func newServiceManager(*config.Config) (serviceManager, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(home, ".config")
	}
	return &systemd{
		unit: filepath.Join(dir, "systemd", "user", serviceName+".service"),
		name: serviceName + ".service",
	}, nil
}

func (s *systemd) installed() bool {
	_, err := os.Stat(s.unit)
	return err == nil
}

// install writes the unit, over the one of an older acron, and enables it,
// so that the user manager starts it at the login of the user.
func (s *systemd) install(exe string, env map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(s.unit), 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(s.unit, []byte(systemdUnit(exe, []string{"daemon"}, env)), 0o644); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	return systemctl("enable", s.name)
}

func (s *systemd) start() error {
	if err := requireInstalled(s); err != nil {
		return err
	}
	return systemctl("start", s.name)
}

func (s *systemd) stop() error {
	if !s.installed() {
		return nil
	}
	return systemctl("stop", s.name)
}

func (s *systemd) restart() error {
	if err := requireInstalled(s); err != nil {
		return err
	}
	return systemctl("restart", s.name)
}

func (s *systemd) uninstall() error {
	if s.installed() {
		// Stopped and disabled before the unit goes; errors of a unit the
		// user manager does not know do not keep it.
		_ = systemctl("disable", "--now", s.name)
	}
	if err := os.Remove(s.unit); err != nil && !os.IsNotExist(err) {
		return err
	}
	return systemctl("daemon-reload")
}

func systemctl(args ...string) error {
	full := append([]string{"--user"}, args...)
	if out, err := runService("systemctl", full...); err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", strings.Join(full, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
