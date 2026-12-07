//go:build unix

package supervise

import (
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// group starts the shell command line in a process group of its own, and
// returns the group (the pid of its leader) and when it started.
func group(t *testing.T, line string) (*exec.Cmd, *Lock) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", line)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	l := &Lock{Group: cmd.Process.Pid, StartedAt: time.Now()}
	t.Cleanup(func() { syscall.Kill(-l.Group, syscall.SIGKILL); cmd.Wait() })
	return cmd, l
}

func groupGone(t *testing.T, g int) {
	t.Helper()
	waitFor(t, "the group gone", func() bool { return syscall.Kill(-g, 0) != nil })
}

func TestKillLeft(t *testing.T) {
	t.Run("the leader gone, its children there", func(t *testing.T) {
		cmd, l := group(t, `sleep 30 & exit 0`)
		cmd.Wait() // the leader is gone, and reaped
		if !KillLeft(l) {
			t.Fatal("not killed")
		}
		groupGone(t, l.Group)
	})
	t.Run("the leader there, started when told", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("the start of a process is known on macOS only")
		}
		_, l := group(t, `sleep 30`)
		if !KillLeft(l) {
			t.Fatal("not killed")
		}
		groupGone(t, l.Group)
	})
	t.Run("the leader there, started at another time", func(t *testing.T) {
		_, l := group(t, `sleep 30`)
		l.StartedAt = l.StartedAt.Add(-time.Hour) // another process of the same ID
		if KillLeft(l) {
			t.Fatal("killed")
		}
		if syscall.Kill(-l.Group, 0) != nil {
			t.Error("the group is gone")
		}
	})
	t.Run("no group", func(t *testing.T) {
		for _, g := range []int{0, 1, -5} {
			if KillLeft(&Lock{Group: g, StartedAt: time.Now()}) {
				t.Errorf("killed %d", g)
			}
		}
		if KillLeft(nil) {
			t.Error("killed nil")
		}
	})
}
