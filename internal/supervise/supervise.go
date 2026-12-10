// Package supervise runs the process of a run apart from the daemon: the
// daemon starts a supervisor (acron supervise) in a session of its own, and
// the supervisor runs the process, writes its output to the log of the run
// within the limit, stops it at its timeout or when asked to (SIGTERM), and
// writes how it ended to a file. The daemon reads that file when the
// supervisor ends.
//
// The files of a run sit next to its log, <run id>.log:
//
//	<run id>.spec.json  what to run (Spec), written by the daemon
//	<run id>.stdin      what to give the process on stdin, removed once opened
//	<run id>.lock       held (flock) by the supervisor while it runs
//	<run id>.lock.json  the supervisor and its process (Lock), written by it
//	<run id>.exit.json  how the process ended (Exit), written by the supervisor
//
// Their formats carry a version, V: a supervisor and a daemon of other
// versions of acron may read each other's files.
package supervise

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Version is the version of the formats of the files.
const Version = 1

// Spec is what a supervisor runs.
type Spec struct {
	V    int      `json:"v"`
	Path string   `json:"path"` // the program, as exec.Cmd.Path
	Args []string `json:"args"` // its arguments, the first its name
	Dir  string   `json:"dir"`
	// Stdin is a file to give the process on stdin, removed once opened;
	// empty for none.
	Stdin string `json:"stdin,omitempty"`
	// Log is the log of the run: the process writes stderr there, and
	// stdout but for Result. The supervisor keeps each within MaxOutput (0
	// for no limit; see outcap).
	Log       string `json:"log"`
	Result    string `json:"result,omitempty"` // a file for stdout (the stream of claude -p); empty for the log
	MaxOutput int64  `json:"max_output"`
	// Timeout is how long the process may run (0 for no limit), and Grace
	// how long it has from SIGTERM to SIGKILL when it is stopped.
	Timeout time.Duration `json:"timeout_ns"`
	Grace   time.Duration `json:"grace_ns"`
}

// The ways a process ends (Exit.Reason).
const (
	ReasonExited  = "exited"  // by itself
	ReasonTimeout = "timeout" // stopped at its timeout
	ReasonStopped = "stopped" // stopped because the supervisor got SIGTERM
	ReasonFailed  = "failed"  // it could not start (Exit.Error)
)

// Exit is how the process of a supervisor ended.
type Exit struct {
	V      int    `json:"v"`
	Reason string `json:"reason"`
	// ExitCode is the exit code of the process, -1 when a signal ended it;
	// nil when it did not start.
	ExitCode *int `json:"exit_code,omitempty"`
	// WaitError is what exec.Cmd.Wait told of the end, such as "exit status
	// 3" or "signal: killed"; empty for a success.
	WaitError       string    `json:"wait_error,omitempty"`
	Error           string    `json:"error,omitempty"` // why it did not start
	StartedAt       time.Time `json:"started_at"`
	FinishedAt      time.Time `json:"finished_at"`
	OutputTruncated bool      `json:"output_truncated,omitempty"` // the log left out some of the output
}

// Lock is what a running supervisor tells of itself, beside its lock: the
// lock file cannot be replaced while it is held, and a reader must not see
// it half written.
type Lock struct {
	V          int       `json:"v"`
	Supervisor int       `json:"supervisor"` // its pid
	Group      int       `json:"group"`      // the process group of the process it runs; 0 before it started
	StartedAt  time.Time `json:"started_at"`
}

func base(log string) string { return strings.TrimSuffix(log, ".log") }

// SpecPath, StdinPath, LockPath, LockInfoPath and ExitPath are the files of
// the run whose log is log.
func SpecPath(log string) string     { return base(log) + ".spec.json" }
func StdinPath(log string) string    { return base(log) + ".stdin" }
func LockPath(log string) string     { return base(log) + ".lock" }
func LockInfoPath(log string) string { return base(log) + ".lock.json" }
func ExitPath(log string) string     { return base(log) + ".exit.json" }

// Files are the files of the run whose log is log, for removing them with it.
func Files(log string) []string {
	return []string{SpecPath(log), StdinPath(log), LockPath(log), LockInfoPath(log), ExitPath(log)}
}

// Prepare writes the files a supervisor reads for spec: the stdin, when not
// nil, and the spec. It removes how a process before ended (per item). It
// returns the path of the spec.
func Prepare(spec *Spec, stdin []byte) (string, error) {
	spec.V = Version
	if err := os.Remove(ExitPath(spec.Log)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	spec.Stdin = ""
	if stdin != nil {
		spec.Stdin = StdinPath(spec.Log)
		if err := os.WriteFile(spec.Stdin, stdin, 0o600); err != nil {
			return "", err
		}
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	path := SpecPath(spec.Log)
	return path, writeFile(path, b)
}

// Command is the supervisor, the program self (acron), for the spec at
// specPath, with the environment of the process, env. It runs in a session
// of its own, apart from the daemon; its stderr, for what it cannot write
// elsewhere, is for the caller to set.
func Command(self, specPath string, env []string) *exec.Cmd {
	cmd := exec.Command(self, "supervise", specPath)
	cmd.Env = env
	detach(cmd)
	return cmd
}

// ReadExit reads how the process of the run whose log is log ended.
func ReadExit(log string) (*Exit, error) {
	b, err := os.ReadFile(ExitPath(log))
	if err != nil {
		return nil, err
	}
	var e Exit
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("%s: %w", ExitPath(log), err)
	}
	return &e, nil
}

// ReadLock reads what the supervisor of the run whose log is log tells of
// itself; an error before it did. Its process runs when Group is not 0.
func ReadLock(log string) (*Lock, error) {
	b, err := os.ReadFile(LockInfoPath(log))
	if err != nil {
		return nil, err
	}
	var l Lock
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("%s: %w", LockInfoPath(log), err)
	}
	return &l, nil
}

// writeLock writes what the supervisor tells of itself.
func writeLock(log string, l Lock) error {
	l.V = Version
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return writeFile(LockInfoPath(log), b)
}

// Cleanup removes the files of the run whose log is log, once its process
// ended and its exit was read.
func Cleanup(log string) {
	for _, f := range Files(log) {
		os.Remove(f)
	}
}

// writeFile writes b to path at once: to a file beside it, renamed over it,
// so that a reader sees all of it or none.
func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
