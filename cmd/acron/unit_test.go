package main

import (
	"strings"
	"testing"
	"time"
)

func TestSystemdUnit(t *testing.T) {
	u := systemdUnit(`/opt/a b/acron$1%`, []string{"daemon"}, map[string]string{
		"PATH":       "/opt/my tools/bin:/usr/bin",
		"ACRON_HOME": `/home/a/"x"\y`,
		"LANG":       "ja_JP.UTF-8",
		"ODD":        "50%",
		"BAD":        "a\nb",
	})
	for _, want := range []string{
		"\n[Install]\nWantedBy=default.target\n",
		"[Unit]\nDescription=acron: persistent cron jobs for AI agents\n",
		"\nConditionFileIsExecutable=/opt/a b/acron$1%%\n",
		"\nStartLimitIntervalSec=0\n\n[Service]\n",
		"\nRestart=always\nRestartSec=10\nKillMode=process\n",
		"\nExecStart=\"/opt/a b/acron$$1%%\" \"daemon\"\n",
		"\nEnvironment=\"PATH=/opt/my tools/bin:/usr/bin\"\n",
		"\nEnvironment=\"ACRON_HOME=/home/a/\\\"x\\\"\\\\y\"\n",
		"\nEnvironment=\"ODD=50%%\"\n",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("the unit has no %q:\n%s", want, u)
		}
	}
	for _, bad := range []string{"multi-user.target", "BAD=", "RestartSec=120", "{{"} {
		if strings.Contains(u, bad) {
			t.Errorf("the unit has %q:\n%s", bad, u)
		}
	}
	if i, j := strings.Index(u, "ACRON_HOME="), strings.Index(u, "PATH="); i > j {
		t.Errorf("the environment is not sorted:\n%s", u)
	}
}

// fakeService records the commands of the service manager, and answers
// with fail for those whose line starts with one of its keys.
type fakeService struct {
	calls []string
	fail  map[string]bool
}

func (f *fakeService) run(name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, line)
	for k := range f.fail {
		if strings.HasPrefix(line, k) {
			return []byte("no"), errFake
		}
	}
	return nil, nil
}

type fakeErr struct{}

func (fakeErr) Error() string { return "exit status 1" }

var errFake = fakeErr{}

func withFakeService(t *testing.T, fail ...string) *fakeService {
	t.Helper()
	f := &fakeService{fail: map[string]bool{}}
	for _, k := range fail {
		f.fail[k] = true
	}
	oldRun, oldSleep := runService, serviceSleep
	runService, serviceSleep = f.run, func(time.Duration) {}
	t.Cleanup(func() { runService, serviceSleep = oldRun, oldSleep })
	return f
}
