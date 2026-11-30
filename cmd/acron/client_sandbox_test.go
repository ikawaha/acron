package main

import (
	"strings"
	"testing"

	genjobs "github.com/ikawaha/acron/gen/jobs"
)

func TestSandboxLines(t *testing.T) {
	yes := true
	got := strings.Join(sandboxLines(&genjobs.Sandbox{}), "\n")
	want := "sandbox\treads the home directory only in the workdir\n\twrites only in the workdir\n\tconnects to no host"
	if got != want {
		t.Errorf("defaults:\n%s\nwant:\n%s", got, want)
	}
	got = strings.Join(sandboxLines(&genjobs.Sandbox{Read: []string{"~/.gitconfig"}, Write: []string{"out"}, Network: []string{"api.github.com", "*.example.com"}, AllowBash: &yes}), "\n")
	want = "sandbox\treads the home directory only in the workdir and ~/.gitconfig, out\n\twrites only in the workdir and out\n\tconnects to api.github.com, *.example.com\n\truns any command of Bash without asking (allow_bash)"
	if got != want {
		t.Errorf("all:\n%s\nwant:\n%s", got, want)
	}
}
