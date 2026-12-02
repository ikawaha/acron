package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCheckArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		help bool
		err  string
	}{
		{"restart", nil, false, ""},
		{"restart", []string{"-h"}, true, ""},
		// Only -h: the others are arguments.
		{"restart", []string{"--help"}, false, "restart takes no arguments"},
		{"status", []string{"help"}, false, "status takes no arguments"},
		{"restart", []string{"now"}, false, `restart takes no arguments: ["now"]`},
		{"daemon", []string{"-x", "-h"}, false, "daemon takes no arguments"},
		// The commands with flags first check their own.
		{"ls", []string{"-h"}, false, ""},
		// The ones with a name first are told -h here; the others go to
		// the command, as a name.
		{"show", []string{"-h"}, true, ""},
		{"logs", []string{"-h"}, true, ""},
		{"token", []string{"-h"}, true, ""},
		{"oauth", []string{"-h"}, true, ""},
		{"show", []string{"--help"}, false, ""},
		{"show", []string{"help"}, false, ""},
		{"show", []string{"job"}, false, ""},
		{"logs", []string{"job", "-h"}, false, ""},
	} {
		t.Run(tc.name+" "+strings.Join(tc.args, " "), func(t *testing.T) {
			var out bytes.Buffer
			old := stdout
			stdout = &out
			defer func() { stdout = old }()
			help, err := checkArgs(tc.name, tc.args)
			if help != tc.help {
				t.Errorf("help = %v, want %v", help, tc.help)
			}
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("err = %v, want %q", err, tc.err)
			}
			if help && !strings.Contains(out.String(), "usage: acron "+tc.name+"\n\n"+commands[tc.name].usage) {
				t.Errorf("usage = %q", out.String())
			}
			if !help && out.Len() > 0 {
				t.Errorf("printed %q", out.String())
			}
		})
	}
	// Each of them is a command.
	for _, set := range []map[string]bool{noArgs, nameFirst} {
		for n := range set {
			if _, ok := commands[n]; !ok {
				t.Errorf("%s is not a command", n)
			}
		}
	}
}
