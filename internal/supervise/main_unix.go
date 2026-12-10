//go:build unix

package supervise

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/ikawaha/acron/internal/outcap"
)

// Main is acron supervise <spec>: it runs the process of the spec and writes
// how it ended. What it cannot write there goes to its stderr, which the
// daemon points at the log of the run.
func Main(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: acron supervise <spec file>; the daemon starts it for each run")
		return 2
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "acron supervise:", err)
		return 1
	}
	var spec Spec
	if err := json.Unmarshal(b, &spec); err != nil || spec.Log == "" {
		fmt.Fprintf(os.Stderr, "acron supervise: %s is not a spec: %v\n", args[0], err)
		return 1
	}
	// The process gets SIGKILL when the thread that started it ends
	// (Pdeathsig, on Linux): the thread is this one, which ends with the
	// supervisor.
	runtime.LockOSThread()
	lock, err := os.OpenFile(LockPath(spec.Log), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "acron supervise:", err)
		return 1
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Fprintf(os.Stderr, "acron supervise: %s is held: another supervisor runs this run\n", lock.Name())
		return 1
	}
	if err := writeLock(spec.Log, Lock{Supervisor: os.Getpid(), StartedAt: time.Now()}); err != nil {
		fmt.Fprintln(os.Stderr, "acron supervise:", err)
		return 1
	}
	e := run(&spec)
	b, err = json.Marshal(e)
	if err == nil {
		err = writeFile(ExitPath(spec.Log), b)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "acron supervise: write how the run ended:", err)
		return 1
	}
	return 0
}

// run runs the process of spec, and tells how it ended.
func run(spec *Spec) *Exit {
	e := &Exit{V: Version, StartedAt: time.Now()}
	fail := func(err error) *Exit {
		e.Reason, e.Error, e.FinishedAt = ReasonFailed, err.Error(), time.Now()
		return e
	}
	log, err := os.OpenFile(spec.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fail(fmt.Errorf("open the log: %w", err))
	}
	defer log.Close()
	out := outcap.New(log, spec.MaxOutput)
	cmd := &exec.Cmd{Path: spec.Path, Args: spec.Args, Dir: spec.Dir, Env: os.Environ(), Stdout: out, Stderr: out}
	var resultCap *outcap.Writer
	if spec.Result != "" {
		result, err := os.OpenFile(spec.Result, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return fail(fmt.Errorf("create result file: %w", err))
		}
		defer result.Close()
		resultCap = outcap.New(result, spec.MaxOutput)
		cmd.Stdout = resultCap
	}
	if spec.Stdin != "" {
		in, err := os.Open(spec.Stdin)
		if err != nil {
			return fail(fmt.Errorf("open the input: %w", err))
		}
		defer in.Close()
		os.Remove(spec.Stdin) // open, it is not needed on disk
		cmd.Stdin = in
	}
	cmd.SysProcAttr = processAttr()
	cmd.WaitDelay = spec.Grace + 5*time.Second // in case the group outlives its SIGKILL

	// SIGTERM stops the process, as its timeout does. A SIGTERM before the
	// process started stops it once it did.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sig)
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	e.StartedAt = time.Now()
	group := cmd.Process.Pid
	if err := writeLock(spec.Log, Lock{Supervisor: os.Getpid(), Group: group, StartedAt: e.StartedAt}); err != nil {
		fmt.Fprintln(os.Stderr, "acron supervise: tell of the process:", err)
	}
	var (
		mu      sync.Mutex
		stopped string // why it was stopped; empty while it was not
	)
	stop := func(why string) {
		mu.Lock()
		defer mu.Unlock()
		if stopped != "" {
			return
		}
		stopped = why
		// The children that ignore SIGTERM, or that the process leaves
		// behind when it exits on it, are killed too.
		syscall.Kill(-group, syscall.SIGTERM)
		time.AfterFunc(spec.Grace, func() { syscall.Kill(-group, syscall.SIGKILL) })
	}
	if spec.Timeout > 0 {
		t := time.AfterFunc(spec.Timeout, func() { stop(ReasonTimeout) })
		defer t.Stop()
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-sig:
			stop(ReasonStopped)
		case <-done:
		}
	}()

	err = cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		// The process succeeded, but something it started in the background
		// kept its output open: what that writes later is not in the log.
		fmt.Fprintln(out, "== the process ended, but a process it started kept its output open; later output is not in the log")
		err = nil
	}
	if err := out.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "acron supervise: write the end of the output:", err)
	}
	if resultCap != nil {
		if err := resultCap.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "acron supervise: write the end of the output of claude:", err)
		}
	}
	e.FinishedAt = time.Now()
	e.OutputTruncated = out.Truncated()
	if cmd.ProcessState != nil {
		code := cmd.ProcessState.ExitCode()
		e.ExitCode = &code
	}
	if err != nil {
		e.WaitError = err.Error()
	}
	mu.Lock()
	e.Reason = stopped
	mu.Unlock()
	if e.Reason == "" {
		e.Reason = ReasonExited
	}
	return e
}

// detach starts the supervisor in a session of its own: not in the process
// group of the daemon, nor of the service that runs it.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// Alive reports whether the supervisor of the run whose log is log runs: it
// holds the lock until it ends, and the lock goes with it however it ends.
func Alive(log string) bool {
	f, err := os.OpenFile(LockPath(log), os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// Supported tells whether processes can run under a supervisor here.
const Supported = true
