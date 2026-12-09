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
		if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
			t.Skip("the start of a process is known on macOS and Linux only")
		}
		cmd, l := group(t, `sleep 30`)
		if !KillLeft(l) {
			t.Fatal("not killed")
		}
		cmd.Wait() // a child of the test: gone once reaped
		groupGone(t, l.Group)
	})
	t.Run("a process forked while the group is killed", func(t *testing.T) {
		if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
			t.Skip("the start of a process is known on macOS and Linux only")
		}
		// The shell forks all the time: on macOS, a kill of the group then
		// misses the process of a fork about 4 times in 10.
		for i := 0; i < 10; i++ {
			cmd, l := group(t, `i=0; while [ $i -lt 100 ]; do sleep 30 & i=$((i+1)); done; wait`)
			time.Sleep(20 * time.Millisecond)
			if !KillLeft(l) {
				t.Fatal("not killed")
			}
			cmd.Wait()
			groupGone(t, l.Group)
		}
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

// The group is the run's when its leader is gone, or there and started
// when told, or gone while its start was read (reaped between the looks).
func TestOfRun(t *testing.T) {
	at := time.Now()
	l := &Lock{Group: 42, StartedAt: at}
	for _, c := range []struct {
		name  string
		alive []bool // what each look tells
		start time.Time
		known bool
		want  bool
	}{
		{"the leader gone", []bool{false}, time.Time{}, false, true},
		{"there, started when told", []bool{true}, at.Add(time.Second), true, true},
		{"there, started later", []bool{true}, at.Add(time.Hour), true, false},
		{"there, its start not known", []bool{true, true}, time.Time{}, false, false},
		{"reaped while its start was read", []bool{true, false}, time.Time{}, false, true},
	} {
		looks := 0
		alive := func(pid int) bool {
			if pid != 42 {
				t.Fatalf("%s: looked at %d", c.name, pid)
			}
			looks++
			return c.alive[min(looks, len(c.alive))-1]
		}
		start := func(int) (time.Time, bool) { return c.start, c.known }
		if got := ofRun(l, alive, start); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The start of a process, where it is known, is when it started.
func TestProcessStart(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the start of a process is known on macOS and Linux only")
	}
	before := time.Now()
	cmd, _ := group(t, `sleep 30`)
	got, ok := processStart(cmd.Process.Pid)
	if !ok || got.Sub(before).Abs() > 2*time.Second {
		t.Errorf("started %s (%v), want about %s", got, ok, before)
	}
	if _, ok := processStart(1 << 30); ok {
		t.Error("the start of no process")
	}
}
