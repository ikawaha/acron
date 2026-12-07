package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	genlocal "github.com/ikawaha/acron/gen/local"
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

// stopFlags reads the flags of a service action: -keep for stop, none for
// the others (see noArgs).
func stopFlags(action string, args []string) (keep bool, err error) {
	if action != "stop" {
		return false, nil
	}
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	k := fs.Bool("keep", false, "leave the runs going on under their supervisors, for the daemon to take back when it starts")
	if err := fs.Parse(args); err != nil {
		return false, err
	}
	if fs.NArg() > 0 {
		return false, fmt.Errorf("stop takes no arguments but -keep: %q", fs.Args())
	}
	return *k, nil
}

// prepareStop tells the daemon, when one answers on the socket, whether its
// stop keeps the runs going on under their supervisors (see the method
// prepare_stop of the local service). A daemon that does not run, or of an
// older acron, does not need it.
func prepareStop(cfg *config.Config, keepRuns bool) {
	c, err := newLocalClient(cfg, 5*time.Second)
	if err != nil {
		return
	}
	_ = c.PrepareStop(context.Background(), &genlocal.PrepareStopPayload{KeepRuns: keepRuns})
}
