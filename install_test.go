package acron_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// installSh runs install.sh, from dir (a copy of it there), with args, and
// with a go, an acron and, when claude is true, a claude of their own, which
// write what they are run with to a log. status is the exit code of acron
// status (1: the daemon does not run). It returns the log and the output.
func installSh(t *testing.T, dir string, claude bool, status string, args ...string) (log []string, out string, err error) {
	t.Helper()
	tmp := t.TempDir()
	fake, gobin := filepath.Join(tmp, "fake"), filepath.Join(tmp, "gobin")
	logFile := filepath.Join(tmp, "log")
	for _, d := range []string{fake, gobin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// go install writes an acron that logs too.
	acron := `echo "acron $*" >>"$LOG"
case $1 in
version) echo v0.0.0-test ;;
status) exit "$FAKE_STATUS" ;;
esac
`
	write(filepath.Join(tmp, "acron"), acron)
	write(filepath.Join(fake, "go"), `echo "go $*" >>"$LOG"
case "$1 $2" in
"env GOBIN") echo "$FAKE_GOBIN" ;;
"env GOPATH") echo /nowhere ;;
"list -m") echo v0.0.0-20261209024158-63f2ebce84d5 ;;
"install "*) cp "$FAKE_ACRON" "$FAKE_GOBIN/acron" ;;
esac
`)
	if claude {
		write(filepath.Join(fake, "claude"), `echo "claude $*" >>"$LOG"`+"\n")
	}
	if dir == "" {
		dir = filepath.Join(tmp, "away")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	src, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(script, src, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	cmd.Env = []string{
		"PATH=" + fake + ":/usr/bin:/bin:/usr/sbin:/sbin",
		"HOME=" + tmp,
		"LOG=" + logFile,
		"FAKE_GOBIN=" + gobin,
		"FAKE_ACRON=" + filepath.Join(tmp, "acron"),
		"FAKE_STATUS=" + status,
	}
	b, err := cmd.CombinedOutput()
	l, _ := os.ReadFile(logFile)
	return strings.Split(strings.TrimSpace(string(l)), "\n"), string(b), err
}

func TestInstallSh(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh is for macOS and Linux")
	}
	const version = "v0.0.0-20261209024158-63f2ebce84d5"
	// The app is left out: install.sh would update the one of the machine.
	for _, c := range []struct {
		name   string
		claude bool
		status string
		args   []string
		want   []string
		out    []string
	}{
		{
			name:   "the latest, the daemon not running",
			status: "1",
			args:   []string{"-no-app"},
			want: []string{
				"go env GOBIN",
				"go list -m -f {{.Version}} github.com/ikawaha/acron@latest",
				"go install github.com/ikawaha/acron/cmd/acron@" + version,
				"acron version",
				"acron status",
				"acron install",
				"acron start",
			},
			out: []string{"Installing acron " + version, "Add "},
		},
		{
			name:   "a ref, the daemon running, registered with Claude Code",
			claude: true,
			status: "0",
			args:   []string{"-no-app", "-mcp", "main"},
			want: []string{
				"go env GOBIN",
				"go list -m -f {{.Version}} github.com/ikawaha/acron@main",
				"go install github.com/ikawaha/acron/cmd/acron@" + version,
				"acron version",
				"acron status",
				"acron install",
				"acron restart",
				"acron mcp -add",
			},
		},
		{
			name:   "the daemon not working is restarted",
			status: "2",
			args:   []string{"-no-app", "-no-mcp"},
			want: []string{
				"go env GOBIN",
				"go list -m -f {{.Version}} github.com/ikawaha/acron@latest",
				"go install github.com/ikawaha/acron/cmd/acron@" + version,
				"acron version",
				"acron status",
				"acron install",
				"acron restart",
			},
		},
		{
			name:   "the command only, not asked without a terminal",
			claude: true,
			status: "1",
			args:   []string{"-no-app", "-no-service"},
			want: []string{
				"go env GOBIN",
				"go list -m -f {{.Version}} github.com/ikawaha/acron@latest",
				"go install github.com/ikawaha/acron/cmd/acron@" + version,
				"acron version",
			},
			out: []string{"later with: acron mcp -add"},
		},
		{
			name:   "-mcp without claude",
			status: "1",
			args:   []string{"-no-app", "-no-service", "-mcp"},
			want: []string{
				"go env GOBIN",
				"go list -m -f {{.Version}} github.com/ikawaha/acron@latest",
				"go install github.com/ikawaha/acron/cmd/acron@" + version,
				"acron version",
			},
			out: []string{"claude is not found"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			log, out, err := installSh(t, "", c.claude, c.status, c.args...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if strings.Join(log, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("run:\n%s\nwant:\n%s\noutput:\n%s", strings.Join(log, "\n"), strings.Join(c.want, "\n"), out)
			}
			for _, o := range c.out {
				if !strings.Contains(out, o) {
					t.Errorf("output without %q:\n%s", o, out)
				}
			}
		})
	}

	t.Run("in a checkout", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module github.com/ikawaha/acron\n\ngo 1.27\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		log, out, err := installSh(t, dir, false, "1", "-no-app", "-no-service")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		want := []string{"go env GOBIN", "go install ./cmd/acron", "acron version"}
		if strings.Join(log, "\n") != strings.Join(want, "\n") || !strings.Contains(out, "Installing acron from "+dir) {
			t.Errorf("run %q, output:\n%s", log, out)
		}
		// Given a ref, it is not the checkout.
		log, out, err = installSh(t, dir, false, "1", "-no-app", "-no-service", "v1.2.3")
		if err != nil || len(log) < 2 || log[1] != "go list -m -f {{.Version}} github.com/ikawaha/acron@v1.2.3" {
			t.Errorf("run %q, %v, output:\n%s", log, err, out)
		}
	})

	t.Run("a flag it does not know", func(t *testing.T) {
		_, out, err := installSh(t, "", false, "1", "-what")
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 2 || !strings.Contains(out, "unknown flag -what") {
			t.Errorf("%v: %s", err, out)
		}
	})
}
