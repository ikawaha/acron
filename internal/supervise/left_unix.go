//go:build unix

package supervise

import (
	"errors"
	"runtime"
	"syscall"
	"time"
)

// killAgain is how long KillLeft goes on killing the group of a run while
// some of it is there (see KillLeft).
const killAgain = 2 * time.Second

// KillLeft kills the process group of the run of a supervisor that is gone
// without telling how the run ended, if the group is still there: a
// supervisor killed (on macOS, its process goes on without it; on Linux,
// the children of its process do). The group is killed when it is surely
// the one of the run:
//
//   - its leader, the process the supervisor started, is gone: the ID of a
//     process group is not used again while the group has members, so
//     those left are of the run;
//   - its leader is there (or ended, not yet reaped), and started when the
//     supervisor said it did (macOS and Linux tell when a process started);
//     a process of the same ID that started later is another one.
//
// On macOS, a process that one of the group forks while the group is killed
// misses the signal, and goes on (Linux kills it with its parent): the
// group is killed again while some of it is there, for at most killAgain.
//
// It tells whether it killed the group.
func KillLeft(l *Lock) bool {
	if l == nil || l.Group <= 1 {
		return false
	}
	if alive(l.Group) {
		started, ok := processStart(l.Group)
		if !ok || started.Sub(l.StartedAt).Abs() > 2*time.Second {
			return false
		}
	}
	if syscall.Kill(-l.Group, syscall.SIGKILL) != nil {
		return false
	}
	if runtime.GOOS != "linux" {
		// The ID of the group is not used again while it has members: those
		// it still has are of the run.
		for deadline := time.Now().Add(killAgain); time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
			if syscall.Kill(-l.Group, syscall.SIGKILL) != nil {
				break
			}
		}
	}
	return true
}

// alive tells whether a process of the ID pid runs, ours or not.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
