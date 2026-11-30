package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// prune keeps the runs past the history that started in the days of the job,
// or of acron, without their logs.
func TestPruneDays(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		name      string
		acronDays int // days of acron; -1 for the default
		jobDays   int
		kept      int // runs kept of the 4, newest first: 1 by history
	}{
		{"the default of 7 days", -1, 0, 3}, // started 1, 3 and 10 days ago: the last goes
		{"none", 0, 0, 1},                   // only the history
		{"the job says 30 days", 0, 30, 4},  // all of them
		{"the job says 2 days", 7, 2, 2},    // the one of 1 day ago
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, st := newTestScheduler(t)
			WithHistory(1)(s)
			WithHistoryDays(tc.acronDays)(s)
			s.now = func() time.Time { return now }
			j := createJob(t, st, "j", "true", store.CatchUpOnce, now)
			j.HistoryDays = tc.jobDays
			var logs []string
			for _, ago := range []int{10, 3, 1, 0} { // oldest first
				at := now.AddDate(0, 0, -ago).Add(-time.Minute)
				path := filepath.Join(t.TempDir(), "run.log")
				if err := os.WriteFile(path, []byte("out"), 0o600); err != nil {
					t.Fatal(err)
				}
				r := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusSuccess, StartedAt: at, FinishedAt: &at, LogPath: path}
				if err := st.CreateRun(ctx, r); err != nil {
					t.Fatal(err)
				}
				logs = append(logs, path)
			}
			s.prune(j)
			runs, err := st.ListRuns(ctx, j.ID, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) != tc.kept {
				t.Errorf("kept %d runs, want %d", len(runs), tc.kept)
			}
			for i, r := range runs {
				if r.OutputPruned != (i > 0) {
					t.Errorf("run %d: output pruned %v", i, r.OutputPruned)
				}
			}
			// Only the log of the newest run is left.
			for i, p := range logs {
				_, err := os.Stat(p)
				if (err == nil) != (i == len(logs)-1) {
					t.Errorf("log %d: %v", i, err)
				}
			}
		})
	}
}
