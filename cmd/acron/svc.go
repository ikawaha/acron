package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/ikawaha/acron/internal/config"
)

// serviceName is the name the daemon is registered with: the label of the
// launchd agent, the systemd user unit acron.service. (On Windows, the task
// is named by the user, see task.go.)
const serviceName = "acron"

// daemonExecutable is the acron the service manager runs: this one, with
// its links resolved, so that the registration keeps working when a link
// moves.
func daemonExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe, nil
}

// runService runs a command of the service manager (launchctl, systemctl,
// sc.exe) and returns what it wrote; tests replace it.
var runService = func(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

// serviceSleep waits between tries of the service manager; tests replace it.
var serviceSleep = time.Sleep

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
