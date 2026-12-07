package supervise

import (
	"fmt"
	"os"
	"os/exec"
)

// Main is acron supervise, which Windows does not have: the daemon runs the
// processes of runs itself there.
func Main(args []string) int {
	fmt.Fprintln(os.Stderr, "acron supervise: not on Windows; the daemon runs the processes of runs itself")
	return 2
}

func detach(cmd *exec.Cmd) {}

// Alive is false: no supervisor runs on Windows.
func Alive(log string) bool { return false }

// Supported tells whether processes can run under a supervisor here.
const Supported = false

// KillLeft does nothing on Windows, which has no supervisors.
func KillLeft(*Lock) bool { return false }
