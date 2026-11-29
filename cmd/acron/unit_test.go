package main

import (
	"strings"
	"testing"
)

func TestSystemdUnit(t *testing.T) {
	u := systemdUnit(map[string]string{
		"PATH":       "/opt/my tools/bin:/usr/bin",
		"ACRON_HOME": `/home/a/"x"\y`,
		"LANG":       "ja_JP.UTF-8",
		"ODD":        "50%",
		"BAD":        "a\nb",
		"TMPL":       "{{Path}}",
	})
	for _, want := range []string{
		"\n[Install]\nWantedBy=default.target\n",
		"[Unit]\nDescription={{Description}}\n",
		"\nStartLimitIntervalSec=0\n\n[Service]\n",
		"\nRestart=always\nRestartSec=10\n",
		"\nExecStart={{Path | cmdEscape}}{{range Arguments}} {{. | cmd}}{{end}}\n",
		"\nEnvironment=\"PATH=/opt/my tools/bin:/usr/bin\"\n",
		"\nEnvironment=\"ACRON_HOME=/home/a/\\\"x\\\"\\\\y\"\n",
		"\nEnvironment=\"ODD=50%%\"\n",
		// sorted by name
		"\nEnvironment=\"ACRON_HOME=",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("the unit has no %q:\n%s", want, u)
		}
	}
	for _, bad := range []string{"multi-user.target", "BAD=", "TMPL=", "RestartSec=120"} {
		if strings.Contains(u, bad) {
			t.Errorf("the unit has %q:\n%s", bad, u)
		}
	}
	if i, j := strings.Index(u, "ACRON_HOME="), strings.Index(u, "PATH="); i > j {
		t.Errorf("the environment is not sorted:\n%s", u)
	}
}
