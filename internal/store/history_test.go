package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

// addRuns records runs of a job of the given statuses, oldest first, and
// returns their IDs.
func addRuns(t *testing.T, st *Store, jobID int64, statuses ...string) []int64 {
	t.Helper()
	var ids []int64
	for i, status := range statuses {
		r := &Run{JobID: jobID, Trigger: TriggerSchedule, Status: status, StartedAt: time.Unix(int64(1000+i), 0), LogPath: status}
		if status == StatusQueued {
			r.QueuedAt = &r.StartedAt
		}
		if err := st.CreateRun(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	return ids
}

func statuses(runs []*Run) []string {
	var out []string
	for _, r := range runs {
		out = append(out, r.Status)
	}
	return out
}

func TestRunSummaries(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	a := newJob(t, st, time.Now())
	b := newJob(t, st, time.Now())
	ids := addRuns(t, st, a.ID, StatusFailed, StatusSuccess, StatusFailed, StatusStopped, StatusSkipped, StatusTimeout,
		StatusAborted, StatusFailed, StatusQueued)
	addRuns(t, st, b.ID, StatusFailed, StatusStopped)

	all, err := st.RunSummaries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	one, err := st.JobRunSummary(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, sum := range []*RunSummary{all[a.ID], one} {
		// The latest 5, oldest first, without the skipped and the queued one.
		if got, want := statuses(sum.Recent), []string{StatusFailed, StatusStopped, StatusTimeout, StatusAborted, StatusFailed}; !slices.Equal(got, want) {
			t.Errorf("recent = %v, want %v", got, want)
		}
		if sum.LastSuccess == nil || sum.LastSuccess.ID != ids[1] {
			t.Errorf("last success = %+v, want run %d", sum.LastSuccess, ids[1])
		}
		// failed, timeout, failed since the success; stopped, skipped and aborted do not count.
		if sum.Failures != 3 {
			t.Errorf("failures = %d, want 3", sum.Failures)
		}
	}
	if sb := all[b.ID]; sb.LastSuccess != nil || sb.Failures != 1 || len(sb.Recent) != 2 {
		t.Errorf("b = %+v", sb)
	}
	last, _ := st.LastRuns(ctx)
	if last[a.ID].Status != StatusFailed || last[a.ID].ID != ids[7] {
		t.Errorf("last run of a = %+v, want the last failure (not the queued one)", last[a.ID])
	}
	if r, _ := st.LastRun(ctx, b.ID); r == nil || r.Status != StatusStopped {
		t.Errorf("last run of b = %+v", r)
	}
	c := newJob(t, st, time.Now())
	if sum, err := st.JobRunSummary(ctx, c.ID); err != nil || sum.LastSuccess != nil || len(sum.Recent) != 0 {
		t.Errorf("no runs: %+v, %v", sum, err)
	}
}

func TestPruneRuns(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())

	// An old success, then failures in a row, with a stop and skips among them.
	seq := []string{StatusSuccess, StatusSuccess, StatusFailed}
	for range 5 {
		seq = append(seq, StatusFailed, StatusSkipped, StatusStopped)
	}
	seq = append(seq, StatusRunning)
	ids := addRuns(t, st, j.ID, seq...)
	lastSuccess, firstFailure := ids[1], ids[2]

	paths, err := st.PruneRuns(ctx, j.ID, 4)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := st.ListRuns(ctx, j.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[int64]string{}
	for _, r := range runs {
		kept[r.ID] = r.Status
	}
	// The running one, the newest 4 of the others that were not skipped, the
	// latest success and the first failure after it, and all 5 skipped (up to 20).
	if len(kept) != 1+4+2+5 {
		t.Errorf("kept %d runs: %v", len(kept), kept)
	}
	if _, ok := kept[lastSuccess]; !ok {
		t.Error("the latest success was deleted")
	}
	if _, ok := kept[firstFailure]; !ok {
		t.Error("the first failure in a row was deleted")
	}
	if _, ok := kept[ids[0]]; ok {
		t.Error("the older success was kept")
	}
	if len(paths) != len(seq)-len(kept) {
		t.Errorf("paths = %v", paths)
	}

	// Skipped runs past KeepSkipped go.
	more := make([]string, KeepSkipped+3)
	for i := range more {
		more[i] = StatusSkipped
	}
	addRuns(t, st, j.ID, more...)
	if _, err := st.PruneRuns(ctx, j.ID, 4); err != nil {
		t.Fatal(err)
	}
	runs, _ = st.ListRuns(ctx, j.ID, 200)
	n := 0
	for _, r := range runs {
		if r.Status == StatusSkipped {
			n++
		}
	}
	if n != KeepSkipped || len(runs) != 1+4+2+KeepSkipped {
		t.Errorf("skipped kept = %d, runs = %d", n, len(runs))
	}
}

// The failures in a row stay counted when the runs that tell them are pruned.
func TestFailuresOutlivePruning(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	addRuns(t, st, j.ID, StatusSuccess, StatusFailed, StatusStopped, StatusFailed, StatusTimeout, StatusFailed, StatusFailed)
	if _, err := st.PruneRuns(ctx, j.ID, 2); err != nil {
		t.Fatal(err)
	}
	sum, _ := st.JobRunSummary(ctx, j.ID)
	if sum.Failures != 5 {
		t.Errorf("failures = %d, want 5", sum.Failures)
	}
	// A run that finishes through FinishRun counts too: a success resets them.
	r := &Run{JobID: j.ID, Trigger: TriggerManual, Status: StatusRunning, StartedAt: time.Now()}
	if err := st.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Status = StatusSuccess
	if err := st.FinishRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	if sum, _ := st.JobRunSummary(ctx, j.ID); sum.Failures != 0 || sum.LastSuccess.ID != r.ID {
		t.Errorf("after a success: %+v", sum)
	}
}
