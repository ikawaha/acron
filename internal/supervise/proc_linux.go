package supervise

import "syscall"

// processAttr starts the process in a process group of its own, which a stop
// signals as a whole, and has it killed if the supervisor dies (so that no
// process runs without one).
func processAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
