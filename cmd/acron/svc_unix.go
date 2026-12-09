//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ikawaha/acron/internal/config"
)

// serviceManager registers the daemon with the service manager of the OS,
// as the user: a launchd agent on macOS (svc_darwin.go), a systemd user
// unit on Linux (svc_linux.go).
type serviceManager interface {
	// install writes the registration, which starts the daemon at the
	// login of the user; it does not start it now.
	install(exe string, env map[string]string) error
	// uninstall stops the daemon and removes the registration.
	uninstall() error
	start() error
	stop() error
	restart() error
	// installed tells whether the registration is there.
	installed() bool
}

// serviceManagerOf is the service manager of this OS; tests replace it.
var serviceManagerOf = newServiceManager

// cmdService runs a service manager action: install, uninstall, start, stop or restart.
func cmdService(action string) func(*config.Config, []string) error {
	return func(cfg *config.Config, args []string) error {
		keep, err := stopFlags(action, args)
		if err != nil {
			return err
		}
		m, err := serviceManagerOf(cfg)
		if err != nil {
			return err
		}
		switch action {
		case "install":
			exe, err := daemonExecutable()
			if err != nil {
				return err
			}
			if err := cfg.EnsureDirs(); err != nil {
				return err
			}
			if err := m.install(exe, serviceEnv(cfg)); err != nil {
				return fmt.Errorf("install: %w", err)
			}
			fmt.Fprintln(stdout, "installed the acron service, which starts the daemon at your login; start it now with: acron start (or acron restart, when it runs)")
			if runtime.GOOS == "linux" {
				lingerHint()
			}
			offerRaycast(cfg)
			return nil
		case "uninstall":
			prepareStop(cfg, false)
			err = m.uninstall()
		case "start":
			err = m.start()
		case "stop":
			prepareStop(cfg, keep)
			err = m.stop()
		case "restart":
			// The runs going on keep going: the daemon started again takes
			// them back.
			prepareStop(cfg, true)
			err = m.restart()
		default:
			return fmt.Errorf("unknown action %q", action)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		fmt.Fprintf(stdout, "%s: done\n", action)
		if action == "stop" && keep {
			fmt.Fprintln(stdout, "the runs going on keep going under their supervisors; the daemon takes them back when it starts")
		}
		return nil
	}
}

// serviceInstalled tells whether the daemon is registered with the service
// manager.
func serviceInstalled(cfg *config.Config) (bool, error) {
	m, err := serviceManagerOf(cfg)
	if err != nil {
		return false, err
	}
	return m.installed(), nil
}

// requireInstalled is the error of an action on a daemon not registered.
func requireInstalled(m serviceManager) error {
	if !m.installed() {
		return fmt.Errorf("the acron service is not installed; install it with: acron install")
	}
	return nil
}

// writeFileAtomic writes the file whole or not at all: a temporary file in
// its directory, renamed over it.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(f.Name(), perm); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// lingerHint tells how to keep the daemon running while the user is logged
// out, when it would not: systemd stops the user manager, and the units it
// runs, at the end of the last session of the user, unless lingering is
// enabled for the user. It does not enable it, which may need root.
func lingerHint() {
	u, err := user.Current()
	if err != nil {
		return
	}
	out, err := exec.Command("loginctl", "show-user", u.Username, "--property=Linger", "--value").Output()
	if err != nil || strings.TrimSpace(string(out)) != "no" {
		return // no systemd-logind, or lingering is enabled
	}
	fmt.Fprintf(stdout, "the daemon starts at your login and stops when you log out; to keep it running while you are logged out (on a server): loginctl enable-linger %s\n", u.Username)
}

// hideConsole does nothing here: only the task of Windows starts the daemon
// with a console of its own.
func hideConsole() {}
