package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/ikawaha/acron/internal/config"
)

// On Windows, the daemon runs as a task of the Task Scheduler that starts
// at the logon of the user, as the user, as a launchd agent does on macOS
// and a systemd user unit on Linux: then the daemon and the CLI are the same
// user, which the socket checks, and the jobs never run as SYSTEM. A task
// sets no environment, so the daemon reads it from serviceEnvFile, which
// `acron daemon -env <file>` names.

// serviceEnvFile is the file in the data directory with the environment
// that the task starts the daemon with.
const serviceEnvFile = "service.env"

// unsafeTaskChars are the characters a task name cannot have.
var unsafeTaskChars = regexp.MustCompile(`[\\/:*?"<>|\s]+`)

// taskName is the name of the task of the daemon of user: one a user, and
// one more for each data directory other than the default (home), so that
// tests and second daemons do not take the place of the first.
func taskName(user, home, defaultHome string) string {
	name := "acron-" + unsafeTaskChars.ReplaceAllString(user, "_")
	if filepath.Clean(home) != filepath.Clean(defaultHome) {
		sum := sha256.Sum256([]byte(filepath.Clean(home)))
		name += "-" + hex.EncodeToString(sum[:4])
	}
	return name
}

// taskXML is the definition of the task, as schtasks /Create /XML takes it
// (UTF-16 with a BOM): at the logon of the user sid, as that user, with no
// time limit, again a minute after it fails, never two at a time, hidden.
func taskXML(sid, exe, envFile, workdir string) []byte {
	esc := func(s string) string {
		var b bytes.Buffer
		for _, r := range s {
			switch r {
			case '&':
				b.WriteString("&amp;")
			case '<':
				b.WriteString("&lt;")
			case '>':
				b.WriteString("&gt;")
			case '"':
				b.WriteString("&quot;")
			default:
				b.WriteRune(r)
			}
		}
		return b.String()
	}
	x := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>acron: persistent cron jobs for AI agents</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>%[1]s</UserId>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>%[1]s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <StartWhenAvailable>true</StartWhenAvailable>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
    <Hidden>true</Hidden>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%[2]s</Command>
      <Arguments>daemon -env "%[3]s"</Arguments>
      <WorkingDirectory>%[4]s</WorkingDirectory>
    </Exec>
  </Actions>
</Task>
`, esc(sid), esc(exe), esc(envFile), esc(workdir))
	u := utf16.Encode([]rune(x))
	out := make([]byte, 2, 2+2*len(u))
	out[0], out[1] = 0xFF, 0xFE // the BOM, little endian
	for _, c := range u {
		out = append(out, byte(c), byte(c>>8))
	}
	return out
}

// writeServiceEnv writes the environment of the daemon of the task to the
// data directory, and returns the path.
func writeServiceEnv(cfg *config.Config) (string, error) {
	env := serviceEnv(cfg)
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("# The environment acron daemon starts with, from the task of acron install.\n")
	for _, k := range keys {
		if strings.ContainsAny(env[k], "\r\n") {
			continue
		}
		fmt.Fprintf(&b, "%s=%s\n", k, env[k])
	}
	path := filepath.Join(cfg.Home, serviceEnvFile)
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// loadServiceEnv sets the environment from the file that writeServiceEnv
// wrote: KEY=VALUE lines; # starts a comment.
func loadServiceEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" {
			return fmt.Errorf("%s: %q is not KEY=VALUE", path, line)
		}
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	return sc.Err()
}
