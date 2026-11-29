package main

import (
	"sort"
	"strings"
)

// systemdUnit is the systemd user unit of the daemon on Linux, as a
// template of kardianos/service (its SystemdScript option), in place of the
// one it writes for system units:
//
//   - WantedBy=default.target, which the user manager starts at the login
//     of the user (a user manager has no multi-user.target, so a unit
//     wanted by it never starts by itself)
//   - started again 10 seconds after it stops, however often
//     (StartLimitIntervalSec=0, in [Unit] where systemd reads it)
//   - the environment of serviceEnv, quoted, so that a value may have
//     spaces, quotes and %
func systemdUnit(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(`[Unit]
Description={{Description}}
ConditionFileIsExecutable={{Path | cmdEscape}}
StartLimitIntervalSec=0

[Service]
ExecStart={{Path | cmdEscape}}{{range Arguments}} {{. | cmd}}{{end}}
Restart=always
RestartSec=10
`)
	for _, k := range keys {
		v := env[k]
		if strings.ContainsAny(v, "\r\n") || strings.Contains(v, "{{") {
			continue // cannot be one line of the unit, or of the template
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
