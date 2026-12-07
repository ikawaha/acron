//go:build windows

package scheduler

import (
	"os/exec"
	"time"
)

// setProcessGroup is a no-op on Windows; exec.CommandContext kills the
// process on cancel, with no grace.
func setProcessGroup(cmd *exec.Cmd, grace time.Duration) {}

// killGroup does nothing on Windows, which has no supervisors of runs.
func killGroup(pgid int) {}

// stopProcess and killProcess do nothing on Windows, which has no
// supervisors of runs.
func stopProcess(pid int) {}
func killProcess(pid int) {}
