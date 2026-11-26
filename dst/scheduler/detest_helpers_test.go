//go:build detest

// Package scheduler holds the In-Process DST of the scheduler of acron with
// detest. The scheduler keeps its state in SQLite, which detest does not
// simulate: the statements run as they are, each at once, and the
// interleavings explored are those at the locks of the scheduler, which the
// tests inject with scheduler.WithLocks.
package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/k1LoW/detest"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// errorLog records the errors the code under test logs, which callers do
// not see: a test checks that there are none.
type errorLog struct {
	mu   sync.Mutex
	errs []string
}

func (l *errorLog) Enabled(_ context.Context, lv slog.Level) bool { return lv >= slog.LevelError }
func (l *errorLog) Handle(_ context.Context, r slog.Record) error {
	msg := r.Message
	r.Attrs(func(a slog.Attr) bool { msg += fmt.Sprintf(" %s=%v", a.Key, a.Value); return true })
	l.mu.Lock()
	l.errs = append(l.errs, msg)
	l.mu.Unlock()
	return nil
}
func (l *errorLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *errorLog) WithGroup(string) slog.Handler      { return l }

func (l *errorLog) reset() {
	l.mu.Lock()
	l.errs = nil
	l.mu.Unlock()
}

func (l *errorLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.errs...)
}

// openStore opens a store of its own for one worker of the exploration.
func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// addDueJob indexes a job as the catalog does for its file, due now, and
// returns its ID.
func addDueJob(t *testing.T, st *store.Store, name string, groups ...string) int64 {
	t.Helper()
	ctx := context.Background()
	due := time.Now().Add(-time.Second)
	j := &store.Job{
		Name: name, Schedule: schedule.MustParse("every 30m"), Kind: store.KindCommand, Command: "true",
		Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, NextRunAt: &due,
		Groups: groups, Weight: 1,
	}
	id, err := st.NewJobID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	j.ID = id
	if err := st.IndexJob(ctx, j, store.File{Path: name + ".yaml"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobState(ctx, id, j.Enabled, j.NextRunAt); err != nil {
		t.Fatal(err)
	}
	return id
}

// queuedRuns counts the queued runs of a job in the store.
func queuedRuns(st *store.Store, jobID int64) (int, error) {
	runs, err := st.QueuedRuns(context.Background())
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range runs {
		if r.JobID == jobID {
			n++
		}
	}
	return n, nil
}

// locks hands the scheduler the mutexes of the simulation.
func locks(s *detest.Sim) func(string) sync.Locker {
	m := map[string]sync.Locker{"mu": s.Mutex("scheduler.mu"), "admit": s.Mutex("scheduler.admit")}
	return func(name string) sync.Locker { return m[name] }
}
