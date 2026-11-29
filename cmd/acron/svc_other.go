//go:build !windows

package main

import (
	"fmt"
	"os/exec"
	"os/user"
	"runtime"
	"strings"

	"github.com/kardianos/service"

	"github.com/ikawaha/acron/internal/config"
)

// cmdService runs a service manager action: install, uninstall, start, stop or restart.
func cmdService(action string) func(*config.Config, []string) error {
	return func(cfg *config.Config, _ []string) error {
		s, err := newService(cfg, &program{cfg: cfg})
		if err != nil {
			return err
		}
		if err := service.Control(s, action); err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		switch action {
		case "install":
			fmt.Println("installed the acron service; start it with: acron start")
			if runtime.GOOS == "linux" {
				lingerHint()
			}
		default:
			fmt.Printf("%s: done\n", action)
		}
		return nil
	}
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
	fmt.Printf("the daemon starts at your login and stops when you log out; to keep it running while you are logged out (on a server): loginctl enable-linger %s\n", u.Username)
}

// hideConsole does nothing here: only the task of Windows starts the daemon
// with a console of its own.
func hideConsole() {}
