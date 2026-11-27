package store

import (
	"fmt"

	"github.com/ikawaha/acron/internal/schedule"
)

// Blackouts returns the windows in which no run of the job starts: its own,
// in the time zone of its schedule, and those of its groups that are
// defined, each in the time zone of its group.
func (j *Job) Blackouts(groups map[string]*Group) (schedule.Blackouts, error) {
	var bs schedule.Blackouts
	if len(j.Blackout) > 0 {
		b, err := schedule.ParseBlackout(j.Blackout, j.Schedule.Timezone)
		if err != nil {
			return nil, err
		}
		bs = append(bs, b)
	}
	for _, name := range j.Groups {
		g, ok := groups[name]
		if !ok || len(g.Blackout) == 0 {
			continue
		}
		b, err := schedule.ParseBlackout(g.Blackout, g.Timezone)
		if err != nil {
			return nil, fmt.Errorf("group %s: %w", name, err)
		}
		bs = append(bs, b)
	}
	return bs, nil
}

// GroupMap indexes groups by name.
func GroupMap(groups []*Group) map[string]*Group {
	m := make(map[string]*Group, len(groups))
	for _, g := range groups {
		m[g.Name] = g
	}
	return m
}
