package supervise

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"
)

// userHz is the unit of the times of /proc (USER_HZ, the clock ticks of
// sysconf(_SC_CLK_TCK)): 100 on Linux, whatever the architecture acron runs
// on.
const userHz = 100

// processStart is when the process pid started, from /proc: its start in
// ticks after the boot (/proc/<pid>/stat), and the boot (btime of
// /proc/stat, in seconds); false when it is not known. A process ended but
// not yet reaped still tells.
func processStart(pid int) (time.Time, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return time.Time{}, false
	}
	// The name of the command, in parentheses, may hold spaces: the fields
	// are those after its end, from the state (field 3) on; the start is
	// field 22.
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return time.Time{}, false
	}
	fields := strings.Fields(s[i+1:])
	if len(fields) < 20 {
		return time.Time{}, false
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	boot, ok := bootTime()
	if !ok {
		return time.Time{}, false
	}
	return boot.Add(time.Duration(ticks) * time.Second / userHz), true
}

// bootTime is when the machine booted, from btime of /proc/stat.
func bootTime() (time.Time, bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "btime "); ok {
			sec, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return time.Time{}, false
			}
			return time.Unix(sec, 0), true
		}
	}
	return time.Time{}, false
}
