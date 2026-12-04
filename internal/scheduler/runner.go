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
	"time"

	"github.com/ikawaha/acron/internal/store"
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
}

// limitLog is where the output of a run goes in its log f: f itself when
// there is no limit, or a capWriter, which close must flush, and which
// tells run whether output was left out.
func (r *Runner) limitLog(f *os.File, run *store.Run) (io.Writer, func()) {
	if r.MaxOutput <= 0 {
		return f, func() {}
	}
	w := newCapWriter(f, r.MaxOutput)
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
	r.perItem(ctx, j, run, log, items, started)
}

// perItem runs a process for each item and sums up their results in run:
// a success when all succeeded; otherwise failed, with the items that did
// in FailedItems. A run that is stopped (canceled, paused, the daemon
// stops) ends there, and the items not run yet are neither.
func (r *Runner) perItem(ctx context.Context, j *store.Job, run *store.Run, f io.Writer, items []store.Item, started func() error) {
	var (
		failures []string
		kinds    = map[string]bool{}
		denied   []string
		calls    []string
		last     store.Run
		failed   *int // the exit code of the last item that failed
	)
	for i, it := range items {
		fmt.Fprintf(f, "== item %d of %d: %s\n", i+1, len(items), it.Key)
		sub := &store.Run{ID: run.ID, JobID: run.JobID, Attempt: run.Attempt, RetryOf: run.RetryOf, RerunOf: run.RerunOf, Input: run.Input}
		r.process(ctx, j, run, sub, f, []store.Item{it}, it.Key, started)
		started = nil // the run is running from the first
		last = *sub
		if sub.CostUSD != nil {
			cost := *sub.CostUSD
			if run.CostUSD != nil {
				cost += *run.CostUSD
			}
			run.CostUSD = &cost
		}
		run.Turns += sub.Turns
		denied = append(denied, sub.DeniedTools...)
		calls = append(calls, sub.DeniedCalls...)
		if sub.Status == store.StatusStopped || sub.Status == store.StatusAborted {
			run.Status, run.Error, run.ExitCode, run.FinishedAt = sub.Status, sub.Error, sub.ExitCode, sub.FinishedAt
			run.DeniedTools, run.DeniedCalls = uniq(denied), firstN(uniq(calls), maxDeniedCalls)
			return
		}
		if sub.Status == store.StatusSuccess {
			run.DoneItems = append(run.DoneItems, it.Key)
			continue
		}
		run.FailedItems = append(run.FailedItems, it.Key)
		failures = append(failures, it.Key+": "+firstLine(sub.Error))
		failed = sub.ExitCode
		kind := sub.ErrorKind
		if sub.Status == store.StatusDenied {
			kind = store.ErrorConfig
		}
		kinds[kind] = true
	}
	run.ExitCode, run.FinishedAt = last.ExitCode, last.FinishedAt
	run.DeniedTools, run.DeniedCalls = uniq(denied), firstN(uniq(calls), maxDeniedCalls)
	if len(run.FailedItems) == 0 {
		run.Status, run.Error = store.StatusSuccess, ""
		return
	}
	run.Status, run.ExitCode = store.StatusFailed, failed
	run.Error = fmt.Sprintf("%d of %d items failed: %s", len(run.FailedItems), len(items), strings.Join(failures, "; "))
	// The failures say whether a run again may fix them: only when none may
	// is the run one that may not.
	switch {
	case len(kinds) == 1 && kinds[store.ErrorConfig]:
		run.ErrorKind = store.ErrorConfig
	case len(kinds) == 1 && kinds[store.ErrorPermanent]:
		run.ErrorKind = store.ErrorPermanent
	case !kinds[""] && !kinds[store.ErrorTransient]:
		run.ErrorKind = store.ErrorPermanent
	}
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
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	finish := func(status string, code *int, errMsg string) {
		now := time.Now()
		out.Status, out.FinishedAt, out.ExitCode, out.Error = status, &now, code, errMsg
	}

	cmd, err := r.command(ctx, j)
	if err != nil {
		finish(store.StatusFailed, nil, err.Error())
		return
	}
	cmd.Stdout = f
	cmd.Stderr = f
	// A prompt job writes its result as JSON on stdout: it is kept apart,
	// and its answer goes to the log once read.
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
	code := cmd.ProcessState.ExitCode()
	codePtr := &code
	if cmd.ProcessState == nil {
		codePtr = nil
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		finish(store.StatusTimeout, codePtr, fmt.Sprintf("timed out after %s", timeout))
	case ctx.Err() != nil:
		// Why it was stopped: canceled or stopped by a pause, on purpose, or
		// the daemon stopped.
		why := context.Cause(ctx)
		status := store.StatusAborted
		if errors.Is(why, ErrCanceled) || errors.Is(why, ErrStoppedByPause) {
			status = store.StatusStopped
		}
		finish(status, codePtr, why.Error())
	case result != nil:
		// The result of claude -p says more than its exit code.
		readResult(result, f, out, err, j.OnDenied)
		finish(out.Status, codePtr, out.Error)
	case err != nil:
		finish(store.StatusFailed, codePtr, err.Error())
	default:
		finish(store.StatusSuccess, codePtr, "")
	}
	if result != nil && out.Status != store.StatusSuccess && out.Status != store.StatusDenied && out.Status != store.StatusFailed {
		copyRaw(result, f) // stopped or timed out: whatever it wrote
	}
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
		args := []string{"-p", "--output-format", "json"}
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
		for _, f := range []string{p, ResultPath(p), p + ".items"} {
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				r.Log.Warn("remove log", "path", f, "err", err)
			}
		}
	}
}
