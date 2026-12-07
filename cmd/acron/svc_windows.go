//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/localsock"
)

// cmdService runs a service manager action, install, uninstall, start, stop
// or restart, on the task of the daemon (see task.go).
func cmdService(action string) func(*config.Config, []string) error {
	return func(cfg *config.Config, args []string) error {
		// Windows has no supervisors of runs: a stop stops them all.
		if _, err := stopFlags(action, args); err != nil {
			return err
		}
		name, err := cfgTaskName(cfg)
		if err != nil {
			return err
		}
		switch action {
		case "install":
			if err := installTask(cfg, name); err != nil {
				return fmt.Errorf("install: %w", err)
			}
			fmt.Fprintf(stdout, "installed the task %s, which starts the daemon at your logon; start it now with: acron start\n", name)
			return nil
		case "uninstall":
			_ = stopDaemon(cfg, name)
			if out, err := schtasks("/Delete", "/TN", name, "/F"); err != nil {
				return fmt.Errorf("uninstall: %w: %s", err, out)
			}
		case "start":
			if out, err := schtasks("/Run", "/TN", name); err != nil {
				return fmt.Errorf("start: %w: %s", err, out)
			}
		case "stop":
			if err := stopDaemon(cfg, name); err != nil {
				return fmt.Errorf("stop: %w", err)
			}
		case "restart":
			if err := stopDaemon(cfg, name); err != nil {
				return fmt.Errorf("restart: %w", err)
			}
			if out, err := schtasks("/Run", "/TN", name); err != nil {
				return fmt.Errorf("restart: %w: %s", err, out)
			}
		default:
			return fmt.Errorf("unknown action %q", action)
		}
		fmt.Fprintf(stdout, "%s: done\n", action)
		return nil
	}
}

func cfgTaskName(cfg *config.Config) (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	def, err := config.DefaultHome()
	if err != nil {
		return "", err
	}
	return taskName(u.Username, cfg.Home, def), nil
}

// installTask registers the task of the daemon of this user. The Windows
// service of an older acron (which ran as SYSTEM) is refused: it is to be
// removed first, as an administrator.
func installTask(cfg *config.Config, name string) error {
	if oldServiceInstalled() {
		return errors.New(`the Windows service "acron" of an older acron is installed, which runs the daemon as SYSTEM; remove it first, as an administrator: sc.exe stop acron && sc.exe delete acron`)
	}
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	envFile, err := writeServiceEnv(cfg)
	if err != nil {
		return err
	}
	sid, err := currentSID()
	if err != nil {
		return err
	}
	def, err := os.CreateTemp("", "acron-task-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(def.Name())
	if _, err := def.Write(taskXML(sid, exe, envFile, cfg.Home)); err != nil {
		def.Close()
		return err
	}
	if err := def.Close(); err != nil {
		return err
	}
	if out, err := schtasks("/Create", "/TN", name, "/XML", def.Name(), "/F"); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

// serviceInstalled tells whether the task of the daemon of this user is
// registered.
func serviceInstalled(cfg *config.Config) (bool, error) {
	name, err := cfgTaskName(cfg)
	if err != nil {
		return false, err
	}
	_, err = runService("schtasks", "/Query", "/TN", name)
	return err == nil, nil
}

// oldServiceInstalled tells whether the Windows service "acron" of an older
// acron is there: sc.exe query answers with 1060 (no such service) when it
// is not.
func oldServiceInstalled() bool {
	_, err := runService("sc.exe", "query", serviceName)
	return err == nil
}

// stopDaemon asks the daemon over the socket to stop, as a signal does on
// the other systems, and waits for it; past the wait, or when it does not
// answer, the task ends it.
func stopDaemon(cfg *config.Config, name string) error {
	if askShutdown(cfg) != nil {
		// No daemon answers: the task ends what may be left of it, and
		// tells an error (in the language of Windows) when nothing runs.
		_, _ = schtasks("/End", "/TN", name)
		return nil
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		c, err := localsock.Dial(ctx, cfg.SocketPath())
		cancel()
		if err != nil {
			return nil // gone
		}
		c.Close()
		time.Sleep(200 * time.Millisecond)
	}
	if out, err := schtasks("/End", "/TN", name); err != nil {
		return fmt.Errorf("the daemon did not stop in 20 seconds, and the task did not end it: %w: %s", err, out)
	}
	return nil
}

// askShutdown asks the daemon to stop, over the socket (the local service).
func askShutdown(cfg *config.Config) error {
	c, err := newLocalClient(cfg, 5*time.Second)
	if err != nil {
		return err
	}
	return c.Shutdown(context.Background())
}

func schtasks(args ...string) ([]byte, error) {
	var out bytes.Buffer
	cmd := exec.Command("schtasks.exe", args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return bytes.TrimSpace(out.Bytes()), err
}

// currentSID is the SID of the user of this process.
func currentSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

var freeConsole = windows.NewLazySystemDLL("kernel32.dll").NewProc("FreeConsole")

// hideConsole detaches the daemon of the task from the console window that
// Windows gives a console program, and sends what it would print nowhere
// (its log goes to daemon.log too).
func hideConsole() {
	_, _, _ = freeConsole.Call()
	if f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
}

// unitStopsRuns is false: the service manager here stops the daemon only.
func unitStopsRuns(*config.Config) bool { return false }
