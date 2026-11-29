package main

import (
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
	env := serviceEnv(cfg)
	opts := service.KeyValue{
		"KeepAlive": true,
		"RunAtLoad": true,
	}
	if runtime.GOOS != "windows" {
		opts["UserService"] = true
	}
	if runtime.GOOS == "linux" {
		// The unit carries the environment itself, quoted.
		opts["SystemdScript"] = systemdUnit(env)
		env = nil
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

// serviceEnv is the environment the service manager starts the daemon
// with. It starts it with a bare one: keep the PATH of the shell that
// installed it, so that jobs find the same commands (claude, git, ...) as in
// the terminal.
func serviceEnv(cfg *config.Config) map[string]string {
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
	return env
}
