package store

import (
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
)

func TestOffset(t *testing.T) {
	spec := schedule.MustParse("0 * * * *")
	seen := map[time.Duration]bool{}
	for _, name := range []string{"a", "b", "c", "backup", "crawl", "report", "sync", "build"} {
		j := &Job{Name: name, Schedule: spec, Spread: 15 * time.Minute}
		off := j.Offset()
		if off < 0 || off >= 15*time.Minute || off%time.Minute != 0 {
			t.Errorf("%s: offset %s", name, off)
		}
		if again := (&Job{Name: name, Spread: 15 * time.Minute}).Offset(); again != off {
			t.Errorf("%s: offset %s, then %s", name, off, again)
		}
		seen[off] = true
		// The next runs are the times of the schedule, the offset after.
		from := time.Date(2026, 11, 29, 10, 30, 0, 0, time.Local)
		next, err := j.Next(from)
		if err != nil || next == nil {
			t.Fatal(err)
		}
		want := time.Date(2026, 11, 29, 11, 0, 0, 0, time.Local).Add(off) // 10:00 + off is before 10:30
		if !next.Equal(want) {
			t.Errorf("%s (offset %s): next after 10:30 = %s, want %s", name, off, next.Format("15:04"), want.Format("15:04"))
		}
		times, err := j.NextN(from, 2)
		if err != nil || len(times) != 2 || !times[0].Equal(want) || !times[1].Equal(want.Add(time.Hour)) {
			t.Errorf("%s: NextN = %v", name, times)
		}
	}
	if len(seen) < 3 {
		t.Errorf("8 jobs got %d offsets only", len(seen))
	}
	if off := (&Job{Name: "a"}).Offset(); off != 0 {
		t.Errorf("no spread: offset %s", off)
	}
}
