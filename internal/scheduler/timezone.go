package scheduler

import (
	"context"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// ApplyTimezone records the time zone of acron, name, in which the jobs
// whose schedule gives none run. When it differs from the one recorded
// before, the next runs of those jobs were computed in the old one: they are
// computed again (see Rezone). It tells how many jobs got a new next run.
// Call it before the scheduler runs, with time.Local set to name.
func ApplyTimezone(ctx context.Context, st *store.Store, name string, now time.Time) (int, error) {
	prev, err := st.Setting(ctx, store.SettingTimezone)
	if err != nil {
		return 0, err
	}
	n := 0
	if prev != "" && prev != name {
		if n, err = Rezone(ctx, st, now); err != nil {
			return n, err
		}
	}
	return n, st.SetSetting(ctx, store.SettingTimezone, name)
}

// Rezone computes again, in the local time zone, the next runs of the
// enabled jobs whose schedule gives no time zone of its own. A next run that
// is still to come becomes the first of the schedule after now; one that has
// passed (missed while the daemon was stopped) becomes the first after it,
// so that it is caught up as catch_up says.
func Rezone(ctx context.Context, st *store.Store, now time.Time) (int, error) {
	jobs, err := st.ListJobs(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, j := range jobs {
		if !j.Enabled || j.NextRunAt == nil || j.Schedule.Timezone != "" {
			continue
		}
		from := now
		if j.NextRunAt.Before(now) {
			from = j.NextRunAt.Add(-time.Second)
		}
		next, err := schedule.Next(j.Schedule, from)
		if err != nil {
			continue // the scheduler pauses it, telling why
		}
		if next != nil && next.Equal(*j.NextRunAt) {
			continue
		}
		if err := st.SetNextRun(ctx, j.ID, next); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
