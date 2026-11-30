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
		// The commands with arguments check their own.
		{"ls", []string{"-h"}, false, ""},
		{"show", []string{"job"}, false, ""},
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
	// Each command that takes no arguments is a command.
	for n := range noArgs {
		if _, ok := commands[n]; !ok {
			t.Errorf("%s is not a command", n)
		}
	}
}
