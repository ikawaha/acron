//go:build unix && !darwin && !linux

package supervise

import "time"

// processStart is not known here: KillLeft kills the group of a run only
// when its leader is gone.
func processStart(int) (time.Time, bool) { return time.Time{}, false }
