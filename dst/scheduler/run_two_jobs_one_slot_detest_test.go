//go:build detest

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/k1LoW/detest"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/service"
	"github.com/ikawaha/acron/internal/store"
)

// fakeRunner runs a job without a process. A run is in progress between two
// yield points, where other processes can go on; it counts the runs of each
// group in progress at once, and the runs of each job.
//
// The processes of a simulation run one at a time, so its fields need no lock.
type fakeRunner struct {
	work      sync.Locker // a mutex of the simulation, taken only to yield
	st        *store.Store
	inGroup   map[string]int
	ran       map[string]int
	over      []string // the runs that started while their group was full
	waitedFor bool     // a run started while the other job had a run waiting
}

func (f *fakeRunner) reset() {
	f.inGroup, f.ran, f.over, f.waitedFor = map[string]int{}, map[string]int{}, nil, false
}

func (f *fakeRunner) Run(_ context.Context, j *store.Job, run *store.Run, started func() error) {
	if started != nil {
		if err := started(); err != nil {
			f.over = append(f.over, fmt.Sprintf("%s: mark running: %v", j.Name, err))
		}
	}
	for _, g := range j.Groups {
		f.inGroup[g]++
		if f.inGroup[g] > 1 {
			f.over = append(f.over, fmt.Sprintf("%s started while group %s had %d runs in progress", j.Name, g, f.inGroup[g]-1))
		}
	}
	if q, err := f.st.QueuedRuns(context.Background()); err == nil && len(q) > 0 {
		f.waitedFor = true
	}
	f.ran[j.Name]++
	// The run is in progress: let the others go on.
	f.work.Lock()
	f.work.Unlock()
	for _, g := range j.Groups {
		f.inGroup[g]--
	}
	now := time.Now()
	code := 0
	run.Status, run.FinishedAt, run.ExitCode = store.StatusSuccess, &now, &code
}

func (f *fakeRunner) RemoveLogs([]string) {}

// Two jobs of a group of one slot, both due, are run by hand at the same time
// (run_job for each), while the scheduler checks the queue (a tick, and the
// wakes after runs end). The group must never run two at once, and both jobs
// must run, with no run left waiting.
func TestTwoJobsShareOneSlotRunOneAtATime(t *testing.T) {
	detest.Explore(t, func(t *testing.T, s *detest.Sim) {
		ctx := context.Background()
		st := openStore(t)
		errLog := &errorLog{}
		log := slog.New(errLog)
		dir := t.TempDir()
		cat := catalog.New(filepath.Join(dir, "jobs"), filepath.Join(dir, "groups"), st, log)
		if err := st.ReplaceGroups(ctx, []*store.Group{{Name: "example-api", MaxConcurrent: 1, FileHash: "x"}}); err != nil {
			t.Fatal(err)
		}
		runner := &fakeRunner{work: s.Mutex("run in progress"), st: st}
		var wakes *detest.Queue
		lock := locks(s)
		names := []string{"sync-orders", "sync-items"}

		var (
			ids        map[string]int64
			sched      *scheduler.Scheduler
			svc        *service.Service
			unexpected []error
		)
		s.Seed(func() {
			for _, id := range ids {
				if err := st.DeleteJob(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			ids = map[string]int64{}
			for _, n := range names {
				ids[n] = addDueJob(t, st, n, "example-api")
			}
			sched = scheduler.New(st, runner, log, scheduler.WithLocks(lock),
				scheduler.WithWake(func() { wakes.Enqueue(s.Current(), detest.Msg{}) }))
			wakes.SeedMsg(detest.Msg{}) // the check when the loop starts
			svc = service.New(st, cat, sched, service.Options{LogDir: filepath.Join(dir, "logs")})
			runner.reset()
			unexpected = nil
			errLog.reset()
		})

		for _, n := range names {
			s.Manual("api-"+n[len("sync-"):], 1, func(p *detest.Proc) error {
				_, err := svc.Run(p.Context(), &genjobs.RunPayload{Name: n})
				var ge interface{ GoaErrorName() string }
				if err != nil && !(errors.As(err, &ge) && ge.GoaErrorName() == "conflict") {
					unexpected = append(unexpected, fmt.Errorf("run_job %s: %w", n, err))
				}
				return nil
			})
		}
		// The loop of the daemon checks the queue when it starts, and again
		// whenever the scheduler wakes it (a run ended, a run was queued). Each
		// wake is a message, and each message one check, one at a time.
		wakes = s.Queue("wake")
		s.OnMessage("loop", wakes, func(p *detest.Proc, _ detest.Msg) error {
			sched.Check(p.Context())
			return nil
		}, detest.Instances(1))

		s.AtQuiescence(func(_ *detest.State) error {
			if len(unexpected) > 0 {
				return unexpected[0]
			}
			if errs := errLog.all(); len(errs) > 0 {
				return fmt.Errorf("the scheduler logged an error: %s", errs[0])
			}
			if len(runner.over) > 0 {
				return fmt.Errorf("the group ran over its slots: %s", runner.over[0])
			}
			for _, n := range names {
				if runner.ran[n] == 0 {
					return fmt.Errorf("%s never ran", n)
				}
			}
			q, err := st.QueuedRuns(context.Background())
			if err != nil {
				return err
			}
			if len(q) > 0 {
				return fmt.Errorf("%d runs are left waiting with the slot free", len(q))
			}
			return nil
		})
		s.Sometimes("a run waited for the slot while the other ran", func(_ *detest.State) bool {
			return runner.waitedFor
		})
		// Every order of up to one preemption: the races of the slots need
		// few, and a depth-first search cut by time leaves the first steps
		// unvaried. MaxPreemptions(2) explored 206,220 runs in 7 minutes with
		// no violation; raise it to run that again.
	}, detest.IterativeBounding(), detest.MaxPreemptions(1))
}
