//go:build unix && !darwin

package supervise

import "time"

// processStart is not known here: KillLeft kills the group of a run only
// when its leader is gone (on Linux, Pdeathsig killed it with the
// supervisor).
func processStart(int) (time.Time, bool) { return time.Time{}, false }
