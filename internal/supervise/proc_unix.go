//go:build unix && !linux

package supervise

import "syscall"

// processAttr starts the process in a process group of its own, which a stop
// signals as a whole. These systems have no Pdeathsig: a process whose
// supervisor is killed goes on without one.
func processAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
