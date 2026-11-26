//go:build windows

package scheduler

import "os/exec"

// setProcessGroup is a no-op on Windows; exec.CommandContext kills the process on cancel.
func setProcessGroup(cmd *exec.Cmd) {}
