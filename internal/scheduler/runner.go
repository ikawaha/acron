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

	logPath := filepath.Join(r.LogDir, strconv.FormatInt(j.ID, 10), strconv.FormatInt(run.ID, 10)+".log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		finish(store.StatusFailed, nil, "create log directory: "+err.Error())
		return
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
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
	cmd.Env = append(os.Environ(), "ACRON_JOB="+j.Name, "ACRON_RUN_ID="+strconv.FormatInt(run.ID, 10))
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
	case err != nil:
		finish(store.StatusFailed, codePtr, err.Error())
	default:
		finish(store.StatusSuccess, codePtr, "")
	}
}

// command builds the process for a job.
func (r *Runner) command(ctx context.Context, j *store.Job) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	switch j.Kind {
	case store.KindCommand:
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(ctx, "cmd", "/C", j.Command)
		} else {
			cmd = exec.CommandContext(ctx, "/bin/sh", "-c", j.Command)
		}
	case store.KindPrompt:
		bin := r.ClaudeBin
		if bin == "" {
			bin = "claude"
		}
		path, err := exec.LookPath(bin)
		if err != nil {
			return nil, fmt.Errorf("claude CLI not found (%s): %w", bin, err)
		}
		args := []string{"-p", "--output-format", "text"}
		if len(j.AllowedTools) > 0 {
			args = append(args, "--allowedTools", strings.Join(j.AllowedTools, ","))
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

// RemoveLogs deletes log files of pruned runs.
func (r *Runner) RemoveLogs(paths []string) {
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			r.Log.Warn("remove log", "path", p, "err", err)
		}
	}
}
