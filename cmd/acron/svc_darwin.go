package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/config"
)

// launchd is the launchd agent of the daemon on macOS:
// ~/Library/LaunchAgents/acron.plist, in the domain of the user's login
// session (gui/<uid>), or of the user (user/<uid>) where there is none, as
// over ssh.
type launchd struct {
	plist string // the path of the property list
	label string
	log   string // where launchd writes what the daemon writes before its own log
	uid   int
}

func newServiceManager(cfg *config.Config) (serviceManager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return &launchd{
		plist: filepath.Join(home, "Library", "LaunchAgents", serviceName+".plist"),
		label: serviceName,
		log:   filepath.Join(cfg.Home, "service.log"),
		uid:   os.Getuid(),
	}, nil
}

// domain is the launchd domain of the agent: that of the login session of
// the user when there is one.
func (l *launchd) domain() string {
	gui := fmt.Sprintf("gui/%d", l.uid)
	if _, err := runService("launchctl", "print", gui); err == nil {
		return gui
	}
	return fmt.Sprintf("user/%d", l.uid)
}

func (l *launchd) target(domain string) string { return domain + "/" + l.label }

// loaded tells whether launchd has the agent in the domain.
func (l *launchd) loaded(domain string) bool {
	_, err := runService("launchctl", "print", l.target(domain))
	return err == nil
}

func (l *launchd) installed() bool {
	_, err := os.Stat(l.plist)
	return err == nil
}

// install writes the property list, over the one of an older acron: a
// loaded agent runs with the new one from its next start.
func (l *launchd) install(exe string, env map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(l.plist), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(l.plist, []byte(launchdPlist(l.label, exe, env, l.log)), 0o644)
}

func (l *launchd) start() error {
	if err := requireInstalled(l); err != nil {
		return err
	}
	d := l.domain()
	if l.loaded(d) {
		// Loaded, and kept alive: start it if it is not running.
		return launchctl("kickstart", l.target(d))
	}
	// Just after a bootout, launchd may still be taking the agent out.
	var err error
	for i := 0; i < 10; i++ {
		if err = launchctl("bootstrap", d, l.plist); err == nil || l.loaded(d) {
			return nil
		}
		serviceSleep(500 * time.Millisecond)
	}
	return err
}

// stop takes the agent out of launchd, which would start it again
// otherwise (KeepAlive); it loads it again at the next login.
func (l *launchd) stop() error {
	d := l.domain()
	if !l.loaded(d) {
		return nil
	}
	return launchctl("bootout", l.target(d))
}

// restart stops the daemon and starts it again, with the property list as
// it is now: the agent is loaded again, as install may have changed it.
func (l *launchd) restart() error {
	if err := l.stop(); err != nil {
		return err
	}
	return l.start()
}

func (l *launchd) uninstall() error {
	if err := l.stop(); err != nil {
		return err
	}
	if err := os.Remove(l.plist); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func launchctl(args ...string) error {
	if out, err := runService("launchctl", args...); err != nil {
		return fmt.Errorf("launchctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// launchdPlist is the property list of the agent: started at the login of
// the user and kept alive, at most every 10 seconds, with the environment
// of serviceEnv.
func launchdPlist(label, exe string, env map[string]string, log string) string {
	x := plistEscape
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + x(label) + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + x(exe) + `</string>
		<string>daemon</string>
	</array>
`)
	if len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
		for _, k := range keys {
			b.WriteString("\t\t<key>" + x(k) + "</key>\n\t\t<string>" + x(env[k]) + "</string>\n")
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString(`	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>StandardOutPath</key>
	<string>` + x(log) + `</string>
	<key>StandardErrorPath</key>
	<string>` + x(log) + `</string>
</dict>
</plist>
`)
	return b.String()
}

// plistEscape escapes s for the text of a property list. Characters XML
// cannot carry (controls but tab and newline) are dropped.
func plistEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r < 0x20 && r != '\t' && r != '\n', r == 0xFFFE, r == 0xFFFF:
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
