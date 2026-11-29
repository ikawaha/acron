//go:build !windows

package main

import (
	"fmt"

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
		default:
			fmt.Printf("%s: done\n", action)
		}
		return nil
	}
}

// hideConsole does nothing here: only the task of Windows starts the daemon
// with a console of its own.
func hideConsole() {}
