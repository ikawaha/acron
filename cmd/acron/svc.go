package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/kardianos/service"

	"github.com/ikawaha/acron/internal/config"
)

// newService describes the daemon to the service manager of the OS: a launchd
// agent on macOS, a systemd user unit on Linux, a service on Windows.
func newService(cfg *config.Config, p service.Interface) (service.Service, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	// The service manager starts the daemon with a bare environment. Keep the
	// PATH of the shell that installed it, so that jobs find the same commands
	// (claude, git, ...) as in the terminal.
	env := map[string]string{
		"ACRON_HOME": cfg.Home,
		"ACRON_ADDR": cfg.Addr,
		"PATH":       os.Getenv("PATH"),
	}
	if h, err := os.UserHomeDir(); err == nil {
		env["HOME"] = h
	}
	// CLAUDE_CONFIG_DIR picks the Claude Code configuration (account,
	// settings, MCP servers) that prompt jobs run with. ACRON_LANG and the
	// locale pick the language of the texts the daemon writes.
	for _, k := range []string{"ACRON_CLAUDE", "CLAUDE_CONFIG_DIR", "ACRON_LANG", "LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	opts := service.KeyValue{
		"KeepAlive": true,
		"RunAtLoad": true,
	}
	if runtime.GOOS != "windows" {
		opts["UserService"] = true
	}
	return service.New(p, &service.Config{
		Name:        "acron",
		DisplayName: "acron",
		Description: "Persistent cron jobs for AI agents",
		Executable:  exe,
		Arguments:   []string{"daemon"},
		EnvVars:     env,
		Option:      opts,
	})
}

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
