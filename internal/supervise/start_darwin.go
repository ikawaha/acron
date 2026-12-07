package supervise

import (
	"time"

	"golang.org/x/sys/unix"
)

// processStart is when the process pid started; false when it is not known.
func processStart(pid int) (time.Time, bool) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || k.Proc.P_pid != int32(pid) {
		return time.Time{}, false
	}
	tv := k.Proc.P_starttime
	return time.Unix(tv.Sec, int64(tv.Usec)*1000), true
}
