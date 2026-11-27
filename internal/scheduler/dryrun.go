package scheduler

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// DryRun is what a run of a job would do now, found without running it.
type DryRun struct {
	// Wait tells why the run would wait now; its Kind is empty when the run
	// would start at once.
	Wait Wait
	// Check is what the check of the job found; nil for a job without one.
	Check *DryCheck
	// WouldRun reports whether the job itself would run: it has no check,
	// or its check found new items.
	WouldRun bool
	// What the process would get: its command line, stdin, working
	// directory and timeout, and the variables acron adds to its
	// environment. Error tells why the command line is not known (claude
	// is not found).
	Args    []string
	Stdin   string
	Env     []string
	Workdir string
	Timeout time.Duration
	Error   string
	// Processes is how many processes the run would start: 1, or one for
	// each item (a check of mode per_item); Args, Stdin and Env are those of
	// the first.
	Processes int
}

// DryCheck is what the check of a job found in a dry run.
type DryCheck struct {
	Command string
	Log     string // what the command wrote to stderr
	Error   string // why it failed; empty when it did not
	Items   []DryItem
}

// Statuses of the items of a dry run.
const (
	DryNew   = "new"   // the run would take it
	DryLater = "later" // new, past max_items: the run after would take it
	DryDone  = "done"  // left out: a run with it succeeded
	DryDead  = "dead"  // left out: it failed max_item_attempts times
)

// DryItem is an item the check of a dry run found, with what a run would do
// with it.
type DryItem struct {
	Key, Line, Status string
}

// dryRunner is a runner that can tell what it would do: Runner.
type dryRunner interface {
	// CheckOnce runs the check of j once, as a dry run, writing its stderr
	// to w.
	CheckOnce(ctx context.Context, j *store.Job, c *store.Check, w io.Writer) ([]store.Item, error)
	Preview(j *store.Job, items []store.Item) (args []string, stdin string, env []string, err error)
}

var _ dryRunner = (*Runner)(nil)

// DryRun tells what a run of a job would do now: whether it would wait, and
// why; what its check finds, if it has one; and what the job would get. It
// runs the check (once), which is to have no side effects, but neither the
// job nor anything else: it records no run, takes no slots and marks no
// items. The check gets ACRON_DRY_RUN=1.
func (s *Scheduler) DryRun(ctx context.Context, j *store.Job) (*DryRun, error) {
	res := &DryRun{Workdir: j.Workdir, Timeout: time.Duration(j.TimeoutSec) * time.Second, WouldRun: true}
	groups, err := s.store.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	res.Wait, err = s.wouldWait(j, store.GroupMap(groups))
	if err != nil {
		return nil, err
	}
	dr, ok := s.runner.(dryRunner)
	if !ok {
		return res, nil
	}
	var take []store.Item
	if c := j.Check; c != nil {
		res.Check = &DryCheck{Command: c.Command}
		var log bytes.Buffer
		found, err := dr.CheckOnce(ctx, j, c, &log)
		res.Check.Log = log.String()
		if err != nil {
			res.Check.Error = err.Error()
			res.WouldRun = false
			return res, nil
		}
		seen := map[string]store.SeenItem{}
		if c.Dedupe {
			if seen, err = s.store.SeenItems(ctx, j.ID); err != nil {
				return nil, err
			}
		}
		for _, it := range found {
			d := DryItem{Key: it.Key, Line: it.Line, Status: DryNew}
			switch seen[it.Key].Status {
			case store.ItemDone:
				d.Status = DryDone
			case store.ItemDead:
				d.Status = DryDead
			default:
				if c.MaxItems > 0 && len(take) >= c.MaxItems {
					d.Status = DryLater
				} else {
					take = append(take, it)
				}
			}
			res.Check.Items = append(res.Check.Items, d)
		}
		if len(take) == 0 {
			res.WouldRun = false
			return res, nil
		}
	}
	res.Processes = 1
	if j.Check.PerItem() && len(take) > 0 {
		res.Processes = len(take)
		take = take[:1]
	}
	args, stdin, env, err := dr.Preview(j, take)
	if j.Check.PerItem() && len(take) > 0 {
		env = append(env, "ACRON_ITEM_KEY="+take[0].Key)
	}
	res.Args, res.Stdin, res.Env = args, stdin, env
	if err != nil {
		res.Error = err.Error()
	}
	return res, nil
}

// wouldWait tells why a run of the job queued now would wait: the job runs
// or waits, a blackout window, or its groups. It does not know the runs that
// wait before it in the queue.
func (s *Scheduler) wouldWait(j *store.Job, groups map[string]*store.Group) (Wait, error) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.running[j.ID]; ok {
		return Wait{Kind: WaitRunning}, nil
	}
	if w, ok := s.waiting[j.ID]; ok && w.Kind != "" {
		return w, nil
	}
	bs, err := j.Blackouts(groups)
	if err != nil {
		return Wait{}, err
	}
	if bs.In(now) {
		return Wait{Kind: WaitBlackout, Until: bs.End(now)}, nil
	}
	w, _ := s.fits(j, groups, s.usage(), map[string]bool{}, now)
	return w, nil
}

// CheckOnce runs the check of j once, as a dry run: it gets ACRON_DRY_RUN=1,
// and its stderr goes to w (up to maxCheckOutput).
func (r *Runner) CheckOnce(ctx context.Context, j *store.Job, c *store.Check, w io.Writer) ([]store.Item, error) {
	return r.check(ctx, j, &store.Run{Attempt: 1}, c, &limited{w: w, n: maxCheckOutput})
}

// Preview tells what the process of a run of j with the items would get:
// its command line and stdin, and the variables acron adds to its
// environment (the values that depend on the run are placeholders).
func (r *Runner) Preview(j *store.Job, items []store.Item) ([]string, string, []string, error) {
	env := []string{"ACRON_JOB=" + j.Name, "ACRON_RUN_ID=<the ID of the run>", "ACRON_ATTEMPT=1"}
	if dir := r.stateDir(j); dir != "" {
		env = append(env, "ACRON_STATE_DIR="+dir)
	}
	if len(items) > 0 {
		env = append(env, "ACRON_ITEMS_FILE="+filepath.Join(r.LogDir, strconv.FormatInt(j.ID, 10), "<the ID of the run>.log.items"),
			"ACRON_ITEMS="+strconv.Itoa(len(items)))
	}
	stdin := stdinOf(j, items)
	cmd, err := r.command(context.Background(), j)
	if err != nil {
		return nil, stdin, env, err
	}
	return cmd.Args, stdin, env, nil
}
