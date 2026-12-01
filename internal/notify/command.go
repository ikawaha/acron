package notify

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/store"
)

// DefaultCommandTimeout is how long a notify command may run.
const DefaultCommandTimeout = time.Minute

// commandGrace is how long a notify command that timed out has from SIGTERM
// to SIGKILL.
const commandGrace = 5 * time.Second

// waitingCommands is how many events may wait for the notify command.
const waitingCommands = 100

// maxCommandOutput is how much of the output of a notify command goes to the
// log of the daemon.
const maxCommandOutput = 2048

// Start starts running the notify commands on the events Notify is given, one
// at a time and in order, until ctx ends. Call it before the notifier
// listens to the store.
func (n *Notifier) Start(ctx context.Context) {
	n.commands = make(chan store.Event, waitingCommands)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-n.commands:
				n.runCommand(ctx, e)
			}
		}
	}()
}

// commandOf tells the command to run on an event and the directory to run it
// in: the job's notify_command in its workdir, or else notify.command of
// config.yaml in the home directory. A file error runs only the one of
// config.yaml, since the broken file cannot be trusted to say.
func (n *Notifier) commandOf(ctx context.Context, e store.Event) (line, dir string) {
	if e.Kind != store.EventFileError && e.JobID != 0 {
		j, err := n.Store.GetJob(ctx, e.JobID)
		switch {
		case err == nil && j.NotifyCommand != "":
			return j.NotifyCommand, j.Workdir
		case err != nil && !errors.Is(err, store.ErrNotFound):
			n.Log.Error("read the job for its notify command", "job", e.JobName, "err", err)
		}
	}
	return n.Command, n.Home
}

// eventVars are the variables CommandEnv may set. Each event sets some of
// them; the others are taken out of the environment the command inherits
// from the daemon, so that a daemon started in a run of a job, which has
// ACRON_JOB and others of that run, does not tell them as the event's.
var eventVars = []string{
	"ACRON_EVENT", "ACRON_EVENT_ID", "ACRON_TEXT", "ACRON_AT", "ACRON_JOB", "ACRON_FILE", "ACRON_STATUS",
	"ACRON_ERROR_KIND", "ACRON_FAILURES", "ACRON_URL", "ACRON_RUN_ID", "ACRON_LOG", "ACRON_ATTEMPT",
}

// withoutEventVars returns env without the variables of eventVars; on
// Windows, whose names of variables are not case sensitive, in any case.
func withoutEventVars(env []string) []string {
	return slices.DeleteFunc(env, func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
		}
		return slices.Contains(eventVars, name)
	})
}

// CommandEnv is the environment variables a notify command reads the event
// from. It leaves out the error of the run and its output, which may hold
// text from outside; the command may read the log at ACRON_LOG.
func CommandEnv(e store.Event, logPath, baseURL, lang string) []string {
	id := "" // a run told of is not recorded as an event
	if e.ID != 0 {
		id = strconv.FormatInt(e.ID, 10)
	}
	env := []string{
		"ACRON_EVENT=" + e.Kind,
		"ACRON_EVENT_ID=" + id,
		"ACRON_TEXT=" + Text(e, lang),
		"ACRON_AT=" + e.At.Format(time.RFC3339),
	}
	if e.Kind == store.EventFileError {
		return append(env, "ACRON_FILE="+e.JobName, "ACRON_URL="+baseURL+"/")
	}
	env = append(env,
		"ACRON_JOB="+e.JobName,
		"ACRON_STATUS="+e.Status,
		"ACRON_ERROR_KIND="+e.ErrorKind,
		"ACRON_FAILURES="+strconv.Itoa(e.Failures),
		"ACRON_URL="+baseURL+"/?job="+url.QueryEscape(e.JobName),
	)
	if e.RunID != 0 {
		env = append(env, "ACRON_RUN_ID="+strconv.FormatInt(e.RunID, 10), "ACRON_LOG="+logPath)
	}
	if e.Kind == store.EventStarted || e.Kind == store.EventFinished {
		env = append(env, "ACRON_ATTEMPT="+strconv.Itoa(max(e.Attempt, 1)))
	}
	return env
}

// runCommand runs the notify command on an event, if there is one. It is not
// tried again when it fails; the log of the daemon tells of it.
func (n *Notifier) runCommand(ctx context.Context, e store.Event) {
	line, dir := n.commandOf(ctx, e)
	if line == "" {
		return
	}
	logPath := e.LogPath
	if logPath == "" && e.RunID != 0 {
		if r, err := n.Store.GetRun(ctx, e.RunID); err == nil {
			logPath = r.LogPath
		}
	}
	timeout := n.CommandTimeout
	if timeout <= 0 {
		timeout = DefaultCommandTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := scheduler.ShellCommand(ctx, line, commandGrace)
	cmd.Dir = dir
	cmd.Env = append(withoutEventVars(cmd.Environ()), CommandEnv(e, logPath, n.BaseURL, n.Lang)...)
	out := &headWriter{max: maxCommandOutput}
	cmd.Stdout, cmd.Stderr = out, out
	start := n.now()
	err := cmd.Run()
	attrs := []any{"event", e.ID, "kind", e.Kind, "job", e.JobName, "took", n.now().Sub(start).Round(time.Millisecond)}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		n.Log.Warn("the notify command timed out", append(attrs, "timeout", timeout, "output", out.String())...)
	case err != nil:
		n.Log.Warn("the notify command failed", append(attrs, "err", err, "output", out.String())...)
	default:
		n.Log.Info("ran the notify command", attrs...)
	}
}

// headWriter keeps the first max bytes written to it.
type headWriter struct {
	buf bytes.Buffer
	max int
	cut bool
}

func (w *headWriter) Write(p []byte) (int, error) {
	room := w.max - w.buf.Len()
	if len(p) > room {
		w.cut = true
	}
	if room > 0 {
		w.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (w *headWriter) String() string {
	if w.cut {
		return w.buf.String() + "..."
	}
	return w.buf.String()
}
