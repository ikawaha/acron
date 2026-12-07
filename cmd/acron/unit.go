package main

import (
	"sort"
	"strings"
)

// systemdUnit is the systemd user unit of the daemon on Linux:
//
//   - WantedBy=default.target, which the user manager starts at the login
//     of the user (a user manager has no multi-user.target, so a unit
//     wanted by it never starts by itself)
//   - started again 10 seconds after it stops, however often
//     (StartLimitIntervalSec=0, in [Unit] where systemd reads it)
//   - KillMode=process: a stop or a restart of the unit stops the daemon
//     only, not the supervisors of the runs going on, which the daemon
//     keeps or stops itself (see Scheduler.shutdown), and the next daemon
//     takes back
//   - the environment of serviceEnv, quoted, so that a value may have
//     spaces, quotes and %
func systemdUnit(exe string, args []string, env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	exec := systemdExecWord(exe)
	for _, a := range args {
		exec += " " + systemdExecWord(a)
	}
	var b strings.Builder
	b.WriteString(`[Unit]
Description=acron: persistent cron jobs for AI agents
ConditionFileIsExecutable=` + strings.ReplaceAll(exe, "%", "%%") + `
StartLimitIntervalSec=0

[Service]
ExecStart=` + exec + `
Restart=always
RestartSec=10
KillMode=process
`)
	for _, k := range keys {
		v := env[k]
		if strings.ContainsAny(v, "\r\n") {
			continue // cannot be one line of the unit
		}
		b.WriteString(`Environment="` + systemdQuote(k+"="+v) + "\"\n")
	}
	b.WriteString(`
[Install]
WantedBy=default.target
`)
	return b.String()
}

// systemdQuote escapes s for the inside of a double-quoted word of a unit
// file: backslashes and quotes, and % of the specifiers.
func systemdQuote(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s)
}

// systemdExecWord is s as one word of ExecStart: quoted, with $ of the
// environment variables escaped too.
func systemdExecWord(s string) string {
	return `"` + strings.ReplaceAll(systemdQuote(s), "$", "$$") + `"`
}
