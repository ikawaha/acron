package scheduler

import (
	"context"
	"errors"
	"fmt"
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
	Log       *slog.Logger
}

// Run executes the job and fills in the result fields of run. started, if not
// nil, is called right before the process starts; if it fails, the process
// is not started.
func (r *Runner) Run(ctx context.Context, j *store.Job, run *store.Run, started func() error) {
	timeout := time.Duration(j.TimeoutSec) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	finish := func(status string, code *int, errMsg string) {
		now := time.Now()
		run.Status = status
		run.FinishedAt = &now
		run.ExitCode = code
		run.Error = errMsg
	}

	logPath := r.logPath(j, run)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		finish(store.StatusFailed, nil, "create log directory: "+err.Error())
		return
	}
	// The check of the run, if any, wrote first: the run goes after it.
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		finish(store.StatusFailed, nil, "create log file: "+err.Error())
		return
	}
	defer f.Close()
	run.LogPath = logPath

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
		if result, err = os.OpenFile(ResultPath(logPath), os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600); err != nil {
			finish(store.StatusFailed, nil, "create result file: "+err.Error())
			return
		}
		defer result.Close()
		cmd.Stdout = result
	}
	cmd.Env = r.env(j, run)
	// The items the check found: after the prompt, marked as data from
	// outside, or on the stdin of a command; and in a file for both.
	if items := run.Input.ItemList(); len(items) > 0 {
		itemsPath := logPath + ".items"
		if err := os.WriteFile(itemsPath, []byte(itemLines(items)), 0o600); err != nil {
			finish(store.StatusFailed, nil, "write the items: "+err.Error())
			return
		}
		cmd.Env = append(cmd.Env, "ACRON_ITEMS_FILE="+itemsPath, "ACRON_ITEMS="+strconv.Itoa(len(items)))
		if j.Kind == store.KindPrompt {
			cmd.Stdin = strings.NewReader(j.Prompt + itemsBlock(j.Name, items))
		} else {
			cmd.Stdin = strings.NewReader(itemLines(items))
		}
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
		readResult(result, f, run, err)
		finish(run.Status, codePtr, run.Error)
	case err != nil:
		finish(store.StatusFailed, codePtr, err.Error())
	default:
		finish(store.StatusSuccess, codePtr, "")
	}
	if result != nil && run.Status != store.StatusSuccess && run.Status != store.StatusDenied && run.Status != store.StatusFailed {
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
