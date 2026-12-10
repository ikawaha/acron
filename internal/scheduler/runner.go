package scheduler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ikawaha/acron/internal/outcap"
	"github.com/ikawaha/acron/internal/store"
	"github.com/ikawaha/acron/internal/supervise"
)

// Runner executes a job and records its output.
type Runner struct {
	LogDir    string // directory for run logs
	StateDir  string // directory of the state directories of the jobs (ACRON_STATE_DIR); empty for none
	ClaudeBin string // path or name of the claude CLI
	// Env is the environment the processes of the runs get, before the
	// variables of acron; nil for the whole environment of the daemon.
	Env []string
	Log *slog.Logger
	// MaxOutput is the most bytes the log of a run holds: past it, the log
	// keeps the beginning and the end of the output. 0 for no limit.
	MaxOutput int64
	// Supervisor is the acron executable, to run each process of a run under
	// a supervisor (acron supervise), apart from the daemon; empty to run
	// them from the daemon. The check of a run runs from the daemon.
	Supervisor string
}

// limitLog is where the output of a run goes in its log f: f itself when
// there is no limit, or an outcap.Writer, which close must flush, and which
// tells run whether output was left out.
func (r *Runner) limitLog(f *os.File, run *store.Run) (io.Writer, func()) {
	if r.MaxOutput <= 0 {
		return f, func() {}
	}
	w := outcap.New(f, r.MaxOutput)
	return w, func() {
		if err := w.Close(); err != nil && r.Log != nil {
			r.Log.Error("write the end of the output", "run", run.ID, "err", err)
		}
		if w.Truncated() {
			run.OutputTruncated = true
		}
	}
}

// Run executes the job and fills in the result fields of run. started, if not
// nil, is called right before the process starts; if it fails, the process
// is not started. A run of a process for each item (Input.PerItem) runs them
// one after another, each with the timeout of the job, and goes on after
// one fails.
func (r *Runner) Run(ctx context.Context, j *store.Job, run *store.Run, started func() error) {
	fail := func(msg string) {
		now := time.Now()
		run.Status, run.FinishedAt, run.Error = store.StatusFailed, &now, msg
	}
	logPath := r.logPath(j, run)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		fail("create log directory: " + err.Error())
		return
	}
	// The check of the run, if any, wrote first: the run goes after it.
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fail("create log file: " + err.Error())
		return
	}
	defer f.Close()
	run.LogPath = logPath
	log, flush := r.limitLog(f, run)
	defer flush()

	items := run.Input.ItemList()
	if run.Input == nil || !run.Input.PerItem || len(items) == 0 {
		r.process(ctx, j, run, run, log, items, "", started)
		return
	}
	r.perItem(ctx, j, run, log, items, started, nil)
}

// perItem runs a process for each item and sums up their results in run:
// a success when all succeeded; otherwise failed, with the items that did
// in FailedItems. A run that is stopped (canceled, paused, the daemon
// stops) ends there, and the items not run yet are neither. It goes on from
// p (the items before p.Next ran), or from the first item for nil. Under
// supervisors, it keeps its progress beside the log, for a daemon started
// again to go on from it; a run the daemon leaves to the next (errLeft)
// starts no other item.
func (r *Runner) perItem(ctx context.Context, j *store.Job, run *store.Run, f io.Writer, items []store.Item, started func() error, p *itemProgress) {
	if p == nil {
		p = &itemProgress{}
	}
	save := func() {
		if r.Supervisor == "" {
			return
		}
		if err := writeProgress(run.LogPath, p); err != nil && r.Log != nil {
			r.Log.Error("keep the progress of the items", "run", run.ID, "err", err)
		}
	}
	for i := p.Next; i < len(items); i++ {
		if errors.Is(context.Cause(ctx), errLeft) {
			return
		}
		it := items[i]
		p.Next, p.Running = i, false
		save()
		fmt.Fprintf(f, "== item %d of %d: %s\n", i+1, len(items), it.Key)
		sub := &store.Run{ID: run.ID, JobID: run.JobID, Attempt: run.Attempt, RetryOf: run.RetryOf, RerunOf: run.RerunOf, Input: run.Input}
		r.process(ctx, j, run, sub, f, []store.Item{it}, it.Key, func() error {
			if started != nil { // the run is running from the first
				if err := started(); err != nil {
					return err
				}
				started = nil
			}
			p.Running = true
			save()
			return nil
		})
		if errors.Is(context.Cause(ctx), errLeft) {
			return // its supervisor goes on, for the next daemon
		}
		if sub.Status == store.StatusStopped || sub.Status == store.StatusAborted {
			p.stopped(run, sub)
			return
		}
		p.add(it, sub)
		p.Next, p.Running = i+1, false
		save()
	}
	p.settle(run, len(items))
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func uniq(s []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// process runs one process of a run, with the items (all of them, or one
// for a run of a process for each item, whose key is item), and fills in
// out: its status, its error, and what the result of claude tells. run is
// the run, for the environment.
func (r *Runner) process(ctx context.Context, j *store.Job, run, out *store.Run, f io.Writer, items []store.Item, item string, started func() error) {
	timeout := time.Duration(j.TimeoutSec) * time.Second
	finish := func(status string, code *int, errMsg string) {
		now := time.Now()
		out.Status, out.FinishedAt, out.ExitCode, out.Error = status, &now, code, errMsg
	}
	// A process the daemon runs itself stops at its timeout by its context;
	// a supervisor keeps the timeout of its process.
	procCtx := ctx
	if r.Supervisor == "" {
		var cancel context.CancelFunc
		procCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	cmd, err := r.command(procCtx, j)
	if err != nil {
		finish(store.StatusFailed, nil, err.Error())
		return
	}
	cmd.Stdout = f
	cmd.Stderr = f
	// A prompt job writes the stream of its session as JSON on stdout: it is
	// kept apart, within the limit of the log, and read once it ends.
	var result *os.File
	if j.Kind == store.KindPrompt {
		if result, err = os.OpenFile(ResultPath(run.LogPath), os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600); err != nil {
			finish(store.StatusFailed, nil, "create result file: "+err.Error())
			return
		}
		defer result.Close()
		cmd.Stdout = result
	}
	cmd.Env = r.env(j, run)
	// The items the check found: after the prompt, marked as data from
	// outside, or on the stdin of a command; and in a file for both.
	if len(items) > 0 {
		itemsPath := run.LogPath + ".items"
		if err := os.WriteFile(itemsPath, []byte(itemLines(items)), 0o600); err != nil {
			finish(store.StatusFailed, nil, "write the items: "+err.Error())
			return
		}
		cmd.Env = append(cmd.Env, "ACRON_ITEMS_FILE="+itemsPath, "ACRON_ITEMS="+strconv.Itoa(len(items)))
		if item != "" {
			cmd.Env = append(cmd.Env, "ACRON_ITEM_KEY="+item)
		}
		cmd.Stdin = strings.NewReader(stdinOf(j, items))
	}
	if run.RerunOf != 0 {
		cmd.Env = append(cmd.Env, "ACRON_RERUN_OF="+strconv.FormatInt(run.RerunOf, 10))
	}
	if run.RetryOf != 0 {
		// A run again may check what the first one left done.
		cmd.Env = append(cmd.Env, "ACRON_RETRY_OF="+strconv.FormatInt(run.RetryOf, 10))
	}
	if r.Supervisor != "" {
		r.supervised(ctx, j, run, out, f, cmd, result, timeout, started, finish)
		return
	}
	var resultCap *outcap.Writer // a supervisor keeps the stream within the limit itself
	if result != nil {
		resultCap = outcap.New(result, r.MaxOutput)
		cmd.Stdout = resultCap
	}
	setProcessGroup(cmd, j.Grace())
	cmd.WaitDelay = j.Grace() + 5*time.Second // in case the group outlives its SIGKILL

	if started != nil {
		if err := started(); err != nil {
			finish(store.StatusFailed, nil, "record start: "+err.Error())
			return
		}
	}
	if err = cmd.Start(); err == nil {
		err = cmd.Wait()
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		// The process succeeded, but something it started in the background
		// kept its output open: what that writes later is not in the log.
		fmt.Fprintln(f, "== the process ended, but a process it started kept its output open; later output is not in the log")
		err = nil
	}
	if resultCap != nil {
		if err := resultCap.Close(); err != nil {
			fmt.Fprintln(f, "== write the end of the output of claude:", err)
		}
	}
	code := cmd.ProcessState.ExitCode()
	codePtr := &code
	if cmd.ProcessState == nil {
		codePtr = nil
	}
	timedOut := errors.Is(procCtx.Err(), context.DeadlineExceeded)
	var stoppedBy error
	if procCtx.Err() != nil && !timedOut {
		stoppedBy = context.Cause(procCtx)
	}
	settle(j, out, f, result, timeout, codePtr, err, timedOut, stoppedBy, finish)
}

// settle tells the status of out from how its process ended, with finish:
// at its timeout; stopped, with why (canceled or stopped by a pause, on
// purpose, or the daemon stopped); or by itself, as waitErr tells (nil for
// exit code 0) and its result, for claude -p. code is its exit code (-1 for a
// signal), nil when it did not start. The tools claude called are counted
// however it ended.
func settle(j *store.Job, out *store.Run, f io.Writer, result *os.File, timeout time.Duration, code *int, waitErr error, timedOut bool, stoppedBy error, finish func(string, *int, string)) {
	var s *stream
	if result != nil {
		s = readStream(result, f)
		s.tools(out)
	}
	switch {
	case timedOut:
		finish(store.StatusTimeout, code, fmt.Sprintf("timed out after %s", timeout))
	case stoppedBy != nil:
		status := store.StatusAborted
		if errors.Is(stoppedBy, ErrCanceled) || errors.Is(stoppedBy, ErrStoppedByPause) {
			status = store.StatusStopped
		}
		finish(status, code, stoppedBy.Error())
	case s != nil:
		// The result of claude -p says more than its exit code.
		s.decide(f, out, waitErr, j.OnDenied)
		finish(out.Status, code, out.Error)
	case waitErr != nil:
		finish(store.StatusFailed, code, waitErr.Error())
	default:
		finish(store.StatusSuccess, code, "")
	}
}

// errSignaled is why a run ends that its supervisor stopped on a signal
// from someone else than the daemon.
var errSignaled = errors.New("stopped by a signal to its supervisor")

// supervised runs the process of cmd under a supervisor (acron supervise,
// see internal/supervise), apart from the daemon, and settles out from how
// it ended. The supervisor writes the output to the log within MaxOutput,
// and keeps the timeout; ctx ending (a cancel, a pause, the daemon stopping)
// has it stop the process, with SIGTERM.
func (r *Runner) supervised(ctx context.Context, j *store.Job, run, out *store.Run, f io.Writer, cmd *exec.Cmd, result *os.File, timeout time.Duration, started func() error, finish func(string, *int, string)) {
	if cmd.Err != nil { // the program was not found
		finish(store.StatusFailed, nil, cmd.Err.Error())
		return
	}
	spec := &supervise.Spec{Path: cmd.Path, Args: cmd.Args, Dir: cmd.Dir, Log: run.LogPath, MaxOutput: r.MaxOutput, Timeout: timeout, Grace: j.Grace()}
	if result != nil {
		spec.Result = result.Name()
	}
	var stdin []byte
	if cmd.Stdin != nil {
		b, err := io.ReadAll(cmd.Stdin)
		if err != nil {
			finish(store.StatusFailed, nil, "read the input: "+err.Error())
			return
		}
		stdin = append([]byte{}, b...) // not nil: a file, empty or not
	}
	// The files of the supervisor stay until the run is recorded (see
	// Scheduler.complete): a daemon that stops first leaves them for the next.
	specPath, err := supervise.Prepare(spec, stdin)
	if err != nil {
		finish(store.StatusFailed, nil, "write what the supervisor runs: "+err.Error())
		return
	}
	// What the supervisor cannot write elsewhere goes to the log.
	stderr, err := os.OpenFile(run.LogPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		finish(store.StatusFailed, nil, "open the log for the supervisor: "+err.Error())
		return
	}
	defer stderr.Close()
	sup := supervise.Command(r.Supervisor, specPath, cmd.Env)
	sup.Stderr = stderr
	if started != nil {
		if err := started(); err != nil {
			finish(store.StatusFailed, nil, "record start: "+err.Error())
			return
		}
	}
	if err := sup.Start(); err != nil {
		finish(store.StatusFailed, nil, "start the supervisor: "+err.Error())
		return
	}
	done := make(chan error, 1)
	go func() { done <- sup.Wait() }()
	// A supervisor that does not end at the timeout and its grace is stopped
	// as at the timeout; one that does not end after it was stopped is
	// killed, with its process group.
	backstop := time.NewTimer(timeout + j.Grace() + time.Minute)
	defer backstop.Stop()
	var (
		supErr  error
		late    bool // stopped by the backstop
		stop    = ctx.Done()
		killAt  <-chan time.Time
		stopSup = func() {
			sup.Process.Signal(syscall.SIGTERM)
			killAt = time.After(j.Grace() + 10*time.Second)
		}
	)
wait:
	for {
		select {
		case supErr = <-done:
			break wait
		case <-stop:
			if errors.Is(context.Cause(ctx), errLeft) {
				return // the supervisor goes on, for the next daemon
			}
			stop = nil
			stopSup()
		case <-backstop.C:
			late = true
			stopSup()
		case <-killAt:
			killAt = nil
			if l, err := supervise.ReadLock(run.LogPath); err == nil && l.Group > 0 {
				killGroup(l.Group)
			}
			sup.Process.Kill()
		}
	}
	ended(ctx, j, run, out, f, result, timeout, late, fmt.Sprint(supErr), finish)
}

// ended settles out from how the supervisor of its run told its process
// ended, or from the supervisor being gone without telling (gone says how,
// for the error): killed, or it could not write its file (its error is then
// in the log). ctx is the context of the run, which tells whether it was
// stopped and why; late, that it was stopped at the timeout by the daemon.
func ended(ctx context.Context, j *store.Job, run, out *store.Run, f io.Writer, result *os.File, timeout time.Duration, late bool, gone string, finish func(string, *int, string)) {
	var stoppedBy error
	if ctx.Err() != nil {
		stoppedBy = context.Cause(ctx)
	}
	e, err := supervise.ReadExit(run.LogPath)
	if err != nil {
		// What its process left goes too (see supervise.KillLeft).
		if l, err := supervise.ReadLock(run.LogPath); err == nil {
			supervise.KillLeft(l)
		}
		if stoppedBy == nil {
			stoppedBy = fmt.Errorf("the supervisor of the run ended without telling how the run ended (%s)", gone)
		}
		settle(j, out, f, result, timeout, nil, nil, late, stoppedBy, finish)
		return
	}
	if e.OutputTruncated {
		run.OutputTruncated = true
	}
	var waitErr error
	if e.WaitError != "" {
		waitErr = errors.New(e.WaitError)
	}
	switch e.Reason {
	case supervise.ReasonFailed:
		finish(store.StatusFailed, nil, e.Error)
	case supervise.ReasonTimeout:
		settle(j, out, f, result, timeout, e.ExitCode, waitErr, true, nil, finish)
	case supervise.ReasonStopped:
		if stoppedBy == nil && !late {
			stoppedBy = errSignaled
		}
		settle(j, out, f, result, timeout, e.ExitCode, waitErr, late && stoppedBy == nil, stoppedBy, finish)
	default: // it ended by itself, even if a stop came as it did
		settle(j, out, f, result, timeout, e.ExitCode, waitErr, false, nil, finish)
	}
	// When it ended, which may be long before a daemon read it.
	if !e.FinishedAt.IsZero() {
		at := e.FinishedAt
		out.FinishedAt = &at
	}
}

// Keeps tells whether the process of run, once it started, goes on when the
// daemon stops, for the next daemon to take back (see Left): it runs under
// a supervisor. A run of a process for each item goes on with the item
// whose process runs, and the next daemon goes on with the others.
func (r *Runner) Keeps(run *store.Run) bool {
	return r.Supervisor != ""
}

func perItem(run *store.Run) bool {
	return run.Input != nil && run.Input.PerItem && len(run.Input.ItemList()) > 0
}

// Leftover is what became of a run that a daemon before left running.
type Leftover int

const (
	// LeftGone: nothing tells how it went, as with a daemon that ran its
	// processes itself; it is aborted.
	LeftGone Leftover = iota
	// LeftEnded: its process ended while no daemon ran; the run is filled
	// in, as Run fills it.
	LeftEnded
	// LeftRunning: its process goes on under its supervisor, for Await.
	LeftRunning
)

// Left tells what became of a run that a daemon before left running, from
// the files of its supervisor, and sets its log. A run of a process for
// each item is taken back (LeftRunning) to go on with its items, from its
// progress: unless the supervisor of its item that ran is gone.
func (r *Runner) Left(j *store.Job, run *store.Run) Leftover {
	run.LogPath = r.logPath(j, run)
	if !supervise.Supported {
		return LeftGone
	}
	if perItem(run) {
		return r.leftItems(run)
	}
	if _, err := os.Stat(supervise.SpecPath(run.LogPath)); err != nil {
		return LeftGone // no supervisor ran it
	}
	if _, err := supervise.ReadExit(run.LogPath); err == nil {
		r.await(context.Background(), j, run, false)
		return LeftEnded
	}
	if supervise.Alive(run.LogPath) {
		return LeftRunning
	}
	// The supervisor is gone without telling: what its process left goes.
	if l, err := supervise.ReadLock(run.LogPath); err == nil {
		supervise.KillLeft(l)
	}
	return LeftGone
}

// leftItems is Left for a run of a process for each item, from its
// progress: between two items, or with the process of one under a
// supervisor that goes on or ended, it goes on; with no progress (a daemon
// that ran the processes itself), or a supervisor gone, it is gone.
func (r *Runner) leftItems(run *store.Run) Leftover {
	p, err := readProgress(run.LogPath)
	if err != nil {
		if l, err := supervise.ReadLock(run.LogPath); err == nil && supervise.Alive(run.LogPath) {
			stopProcess(l.Supervisor)
		}
		return LeftGone
	}
	if !p.Running || supervise.Alive(run.LogPath) {
		return LeftRunning
	}
	if _, err := supervise.ReadExit(run.LogPath); err == nil {
		return LeftRunning
	}
	if l, err := supervise.ReadLock(run.LogPath); err == nil {
		supervise.KillLeft(l)
	}
	return LeftGone
}

// Await waits for the process of a run taken back (LeftRunning) to end, and
// fills in run as Run does; for a run of a process for each item, it goes
// on with the items left. ctx ending stops it, as it stops a run that the
// daemon started: by SIGTERM to its supervisor.
func (r *Runner) Await(ctx context.Context, j *store.Job, run *store.Run) {
	r.await(ctx, j, run, true)
}

// await waits for the supervisor of run to end, when wait (it was not a
// child of this daemon: its lock tells when it ends), and fills in run from
// how it ended.
func (r *Runner) await(ctx context.Context, j *store.Job, run *store.Run, wait bool) {
	timeout := time.Duration(j.TimeoutSec) * time.Second
	finish := func(status string, code *int, errMsg string) {
		now := time.Now()
		run.Status, run.FinishedAt, run.ExitCode, run.Error = status, &now, code, errMsg
	}
	// The daemon writes the answer of claude to the log, as for a run it
	// started, within the limit of the log.
	lf, err := os.OpenFile(run.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		finish(store.StatusFailed, nil, "open the log: "+err.Error())
		return
	}
	defer lf.Close()
	f, flush := r.limitLog(lf, run)
	defer flush()
	var result *os.File
	if j.Kind == store.KindPrompt {
		// A run a daemon of before the stream started kept its result apart.
		for _, p := range []string{ResultPath(run.LogPath), legacyResultPath(run.LogPath)} {
			if result, err = os.Open(p); err == nil {
				defer result.Close()
				break
			}
			result = nil
		}
	}
	if wait && perItem(run) {
		r.awaitItems(ctx, j, run, f, result, timeout)
		return
	}
	late := false
	if wait {
		late = r.watch(ctx, j, run, timeout)
		if errors.Is(context.Cause(ctx), errLeft) {
			return // the supervisor goes on, for the next daemon
		}
	}
	ended(ctx, j, run, run, f, result, timeout, late, "it was gone", finish)
}

// awaitItems goes on with a run of a process for each item taken back, from
// its progress: it waits for the process of the item that ran, if any, and
// takes how it ended, then runs the items left.
func (r *Runner) awaitItems(ctx context.Context, j *store.Job, run *store.Run, f io.Writer, result *os.File, timeout time.Duration) {
	items := run.Input.ItemList()
	p, err := readProgress(run.LogPath)
	if err != nil {
		now := time.Now()
		run.Status, run.FinishedAt, run.Error = store.StatusAborted, &now, "the progress of the items is gone: "+err.Error()
		return
	}
	if p.Running && p.Next < len(items) {
		late := r.watch(ctx, j, run, timeout)
		if errors.Is(context.Cause(ctx), errLeft) {
			return
		}
		sub := &store.Run{ID: run.ID, JobID: run.JobID, Attempt: run.Attempt, RetryOf: run.RetryOf, RerunOf: run.RerunOf, Input: run.Input, LogPath: run.LogPath}
		ended(ctx, j, run, sub, f, result, timeout, late, "it was gone", func(status string, code *int, errMsg string) {
			now := time.Now()
			sub.Status, sub.FinishedAt, sub.ExitCode, sub.Error = status, &now, code, errMsg
		})
		if sub.Status == store.StatusStopped || sub.Status == store.StatusAborted {
			p.stopped(run, sub)
			return
		}
		p.add(items[p.Next], sub)
		p.Next, p.Running = p.Next+1, false
	}
	r.perItem(ctx, j, run, f, items, nil, p)
}

// watch waits for the supervisor of run, not a child of the daemon, to end:
// until it lets go of its lock. ctx ending stops it with SIGTERM, and so
// does the timeout and the grace of the run, past a minute (it tells that
// it did: late); one that does not end after it is killed, with its process
// group.
func (r *Runner) watch(ctx context.Context, j *store.Job, run *store.Run, timeout time.Duration) (late bool) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	backstop := time.NewTimer(time.Until(run.StartedAt.Add(timeout + j.Grace() + time.Minute)))
	defer backstop.Stop()
	var (
		stop   = ctx.Done()
		killAt <-chan time.Time
	)
	lock := func() *supervise.Lock {
		if l, err := supervise.ReadLock(run.LogPath); err == nil && supervise.Alive(run.LogPath) {
			return l
		}
		return nil
	}
	stopSup := func() {
		if l := lock(); l != nil {
			stopProcess(l.Supervisor)
		}
		killAt = time.After(j.Grace() + 10*time.Second)
	}
	for supervise.Alive(run.LogPath) {
		select {
		case <-tick.C:
		case <-stop:
			if errors.Is(context.Cause(ctx), errLeft) {
				return false
			}
			stop = nil
			stopSup()
		case <-backstop.C:
			late = true
			stopSup()
		case <-killAt:
			killAt = nil
			if l := lock(); l != nil {
				killGroup(l.Group)
				killProcess(l.Supervisor)
			}
		}
	}
	return late
}

// command builds the process for a job.
func (r *Runner) command(ctx context.Context, j *store.Job) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	switch j.Kind {
	case store.KindCommand:
		cmd = shell(ctx, j.Command)
	case store.KindPrompt:
		// The job was checked when it was saved, but the input of a rerun
		// or a retry may be from before those checks.
		if err := j.ValidAgentArgs(); err != nil {
			return nil, err
		}
		bin := r.ClaudeBin
		if bin == "" {
			bin = "claude"
		}
		path, err := exec.LookPath(bin)
		if err != nil {
			return nil, fmt.Errorf("claude CLI not found (%s): %w", bin, err)
		}
		// The stream of the session tells of the tools that failed, which
		// the result alone does not; -p takes it with --verbose only.
		args := []string{"-p", "--output-format", "stream-json", "--verbose"}
		if len(j.AllowedTools) > 0 {
			args = append(args, "--allowedTools", strings.Join(j.AllowedTools, ","))
		}
		if len(j.DisallowedTools) > 0 {
			args = append(args, "--disallowedTools", strings.Join(j.DisallowedTools, ","))
		}
		if j.Tools != nil { // empty: no built-in tools
			args = append(args, "--tools", strings.Join(j.Tools, ","))
		}
		if j.PermissionMode != "" {
			args = append(args, "--permission-mode", j.PermissionMode)
		}
		if j.Model != "" {
			args = append(args, "--model", j.Model)
		}
		if j.Sandbox != nil {
			if runtime.GOOS == "windows" {
				return nil, errors.New("sandbox: Claude Code has no sandbox on Windows; take sandbox out of the job to run it")
			}
			g, err := store.DefaultGuard()
			if err != nil {
				return nil, err
			}
			settings, err := j.Sandbox.Settings(j.Workdir, g)
			if err != nil {
				return nil, err
			}
			// Only the settings of the user: those of the project are in the
			// workdir, which the job may have checked out from someone else
			// (a pull request), and could widen the sandbox.
			args = append(args, "--settings", settings, "--setting-sources", "user")
		}
		cmd = exec.CommandContext(ctx, path, args...)
		// The prompt goes through stdin so that it is never mistaken for a flag.
		cmd.Stdin = strings.NewReader(j.Prompt)
	default:
		return nil, fmt.Errorf("unknown job kind %q", j.Kind)
	}
	cmd.Dir = j.Workdir
	return cmd, nil
}

// shell builds the process that runs line in the shell: /bin/sh -c, or
// cmd /C on Windows.
func shell(ctx context.Context, line string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.CommandContext(ctx, "cmd", "/C", line)
	}
	return exec.CommandContext(ctx, "/bin/sh", "-c", line)
}

// ShellCommand builds the process that runs line in the shell, as a command
// job runs, in its own process group: when ctx ends, it gets SIGTERM, and
// SIGKILL after grace.
func ShellCommand(ctx context.Context, line string, grace time.Duration) *exec.Cmd {
	cmd := shell(ctx, line)
	setProcessGroup(cmd, grace)
	cmd.WaitDelay = grace + 5*time.Second
	return cmd
}

// RemoveLogs deletes log files of pruned runs.
func (r *Runner) RemoveLogs(paths []string) {
	for _, p := range paths {
		for _, f := range append([]string{p, ResultPath(p), legacyResultPath(p), p + ".items", progressPath(p)}, supervise.Files(p)...) {
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				r.Log.Warn("remove log", "path", f, "err", err)
			}
		}
	}
}
