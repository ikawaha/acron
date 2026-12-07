//go:build !windows

package scheduler

import (
	"os/exec"
	"syscall"
	"time"
)

// setProcessGroup starts the job in its own process group. To stop it, it
// sends SIGTERM to the whole group, so that the job can clean up, and SIGKILL
// after grace, so that neither the job nor its children outlive it.
func setProcessGroup(cmd *exec.Cmd, grace time.Duration) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		pgid := cmd.Process.Pid
		// The children that ignore SIGTERM, or that the job leaves behind
		// when it exits on it, are killed too.
		time.AfterFunc(grace, func() { syscall.Kill(-pgid, syscall.SIGKILL) })
		return syscall.Kill(-pgid, syscall.SIGTERM)
	}
}

// killGroup kills the process group pgid.
func killGroup(pgid int) { syscall.Kill(-pgid, syscall.SIGKILL) }
