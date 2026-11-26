//go:build !windows

package scheduler

import (
	"os/exec"
	"syscall"
)

// setProcessGroup starts the job in its own process group and, on cancel,
// kills the whole group so that children of the job do not outlive it.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
