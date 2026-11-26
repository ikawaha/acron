//go:build detest

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/k1LoW/detest"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/service"
	"github.com/ikawaha/acron/internal/store"
)

// A job is due, and the user runs it by hand at the same moment: run_job
// (Service.Run, Scheduler.RunNow) and a tick of the scheduler (Check:
// dispatch, then admit) both put it in the queue. The job is in a group that
// is not defined, so its run waits and never starts: only the queue is
// looked at. A job must never have two runs in the queue.
func TestRunNowAndTickQueueSameJobOnce(t *testing.T) {
	detest.Explore(t, func(t *testing.T, s *detest.Sim) {
		st := openStore(t)
		errLog := &errorLog{}
		log := slog.New(errLog)
		dir := t.TempDir()
		cat := catalog.New(filepath.Join(dir, "jobs"), filepath.Join(dir, "groups"), st, log)
		runner := &scheduler.Runner{LogDir: filepath.Join(dir, "logs"), Log: log}
		lock := locks(s)

		var (
			jobID      int64
			sched      *scheduler.Scheduler
			svc        *service.Service
			apiResult  string // queued, conflict, or the unexpected error
			unexpected []error
			// The scheduler is asked whether the job waits by a process of its
			// own once api and loop are done, as Queued takes the lock of the
			// simulation, which only a process can.
			apiDone, loopDone, checked, marked bool
		)
		s.Seed(func() {
			// A new job (and so no runs), scheduler and service for every run.
			if jobID != 0 {
				if err := st.DeleteJob(context.Background(), jobID); err != nil {
					t.Fatal(err)
				}
			}
			jobID = addDueJob(t, st, "sync-orders", "example-api")
			sched = scheduler.New(st, runner, log, scheduler.WithLocks(lock))
			svc = service.New(st, cat, sched, service.Options{LogDir: filepath.Join(dir, "logs")})
			apiResult, unexpected = "", nil
			apiDone, loopDone, checked, marked = false, false, false, false
			errLog.reset()
		})

		s.Manual("api", 1, func(p *detest.Proc) error {
			r, err := svc.Run(p.Context(), &genjobs.RunPayload{Name: "sync-orders"})
			var ge interface{ GoaErrorName() string }
			switch {
			case err == nil && r.Status == store.StatusQueued:
				apiResult = "queued"
			case errors.As(err, &ge) && ge.GoaErrorName() == "conflict":
				apiResult = "conflict"
			default:
				apiResult = fmt.Sprintf("run %+v, err %v", r, err)
				unexpected = append(unexpected, fmt.Errorf("api: %s", apiResult))
			}
			apiDone = true
			return nil
		})
		s.Manual("loop", 1, func(p *detest.Proc) error {
			sched.Check(p.Context())
			loopDone = true
			return nil
		})
		s.Manual("check", 1, func(p *detest.Proc) error {
			_, marked = sched.Queued(jobID)
			checked = true
			return nil
		}, detest.When(func() bool { return apiDone && loopDone }))

		s.AtQuiescence(func(_ *detest.State) error {
			if len(unexpected) > 0 {
				return unexpected[0]
			}
			if errs := errLog.all(); len(errs) > 0 {
				return fmt.Errorf("the scheduler logged an error: %s", errs[0])
			}
			n, err := queuedRuns(st, jobID)
			if err != nil {
				return err
			}
			if n > 1 {
				return fmt.Errorf("job sync-orders has %d runs in the queue, want at most 1 (api: %s)", n, apiResult)
			}
			if !checked {
				return fmt.Errorf("the check after api and loop did not run")
			}
			if n == 1 && !marked {
				return fmt.Errorf("job sync-orders has a run in the queue, but the scheduler does not know it waits")
			}
			return nil
		})
		s.Sometimes("the api queued the run, and the tick found it queued", func(_ *detest.State) bool {
			return apiResult == "queued"
		})
		s.Sometimes("the tick queued the run, and the api was refused", func(_ *detest.State) bool {
			return apiResult == "conflict"
		})
	})
}
