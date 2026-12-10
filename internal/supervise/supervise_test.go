//go:build unix

package supervise

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary is the supervisor too: acron supervise <spec>.
func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == "supervise" {
		os.Exit(Main(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// start starts a supervisor of the shell command line, like the daemon does.
func start(t *testing.T, line string, stdin []byte, edit func(*Spec)) (*Spec, *exec.Cmd) {
	t.Helper()
	dir := t.TempDir()
	spec := &Spec{Path: "/bin/sh", Args: []string{"/bin/sh", "-c", line}, Dir: dir, Log: filepath.Join(dir, "7.log"), Timeout: time.Minute, Grace: time.Second}
	if edit != nil {
		edit(spec)
	}
	path, err := Prepare(spec, stdin)
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command(os.Args[0], path, append(os.Environ(), "TEST_VAR=from the job"))
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return spec, cmd
}

// end waits for the supervisor and reads how the process ended.
func end(t *testing.T, spec *Spec, cmd *exec.Cmd) (*Exit, string) {
	t.Helper()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the supervisor: %v", err)
	}
	e, err := ReadExit(spec.Log)
	if err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(spec.Log)
	return e, string(log)
}

// started is whether the supervisor of the run whose log is log told of the
// process it started.
func started(log string) bool {
	l, err := ReadLock(log)
	return err == nil && l.Group != 0
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// A process that ends by itself: its exit code, its output in the log, its
// stdin and environment; the lock is held while it runs.
func TestExited(t *testing.T) {
	spec, cmd := start(t, `read x; echo "out:$x"; echo "err:$TEST_VAR" >&2; [ -e marker ] || touch marker; sleep 0.3; exit 3`, []byte("hello\n"), nil)
	waitFor(t, "the lock", func() bool { return Alive(spec.Log) && started(spec.Log) })
	if l, err := ReadLock(spec.Log); err != nil || l.Supervisor != cmd.Process.Pid || l.Group == 0 {
		t.Errorf("lock: %+v, %v", l, err)
	}
	e, log := end(t, spec, cmd)
	if e.Reason != ReasonExited || e.ExitCode == nil || *e.ExitCode != 3 || e.WaitError != "exit status 3" || e.V != Version {
		t.Errorf("exit = %+v", e)
	}
	if log != "out:hello\nerr:from the job\n" {
		t.Errorf("log = %q", log)
	}
	if _, err := os.Stat(StdinPath(spec.Log)); err == nil {
		t.Error("the stdin file is left")
	}
	if Alive(spec.Log) {
		t.Error("the lock is held after the end")
	}
	if !e.FinishedAt.After(e.StartedAt) {
		t.Errorf("started %s, finished %s", e.StartedAt, e.FinishedAt)
	}
	Cleanup(spec.Log)
	for _, f := range Files(spec.Log) {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s is left", f)
		}
	}
}

// The stdout of a prompt run goes to its result file, stderr to the log.
func TestResult(t *testing.T) {
	spec, cmd := start(t, `echo '{"result":"ok"}'; echo warning >&2`, nil, func(s *Spec) { s.Result = filepath.Join(s.Dir, "7.json") })
	e, log := end(t, spec, cmd)
	b, _ := os.ReadFile(spec.Result)
	if e.Reason != ReasonExited || *e.ExitCode != 0 || e.WaitError != "" || string(b) != "{\"result\":\"ok\"}\n" || log != "warning\n" {
		t.Errorf("exit %+v, result %q, log %q", e, b, log)
	}
}

// At its timeout, the process group is stopped, children too.
func TestTimeout(t *testing.T) {
	at := time.Now()
	spec, cmd := start(t, `sleep 30 & wait`, nil, func(s *Spec) { s.Timeout = 500 * time.Millisecond })
	e, _ := end(t, spec, cmd)
	if d := time.Since(at); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	if e.Reason != ReasonTimeout || e.ExitCode == nil || *e.ExitCode != -1 {
		t.Errorf("exit = %+v", e)
	}
}

// SIGTERM to the supervisor stops the process: it may clean up, and gets
// SIGKILL after the grace when it does not end.
func TestStopped(t *testing.T) {
	t.Run("cleans up", func(t *testing.T) {
		spec, cmd := start(t, `trap 'echo bye > cleaned; exit 0' TERM; touch ready; while :; do sleep 0.05; done`, nil, nil)
		waitFor(t, "the trap", func() bool { _, err := os.Stat(filepath.Join(spec.Dir, "ready")); return err == nil })
		cmd.Process.Signal(syscall.SIGTERM)
		e, _ := end(t, spec, cmd)
		if e.Reason != ReasonStopped || *e.ExitCode != 0 {
			t.Errorf("exit = %+v", e)
		}
		if _, err := os.Stat(filepath.Join(spec.Dir, "cleaned")); err != nil {
			t.Errorf("did not clean up: %v", err)
		}
	})
	t.Run("SIGKILL after the grace", func(t *testing.T) {
		spec, cmd := start(t, `trap '' TERM; touch ready; while :; do sleep 0.05; done`, nil, func(s *Spec) { s.Grace = 500 * time.Millisecond })
		waitFor(t, "the trap", func() bool { _, err := os.Stat(filepath.Join(spec.Dir, "ready")); return err == nil })
		at := time.Now()
		cmd.Process.Signal(syscall.SIGTERM)
		e, _ := end(t, spec, cmd)
		if d := time.Since(at); d < 500*time.Millisecond || d > 4*time.Second {
			t.Errorf("ended after %s, want about the grace", d)
		}
		if e.Reason != ReasonStopped || *e.ExitCode != -1 || e.WaitError != "signal: killed" {
			t.Errorf("exit = %+v", e)
		}
	})
}

// The log keeps the beginning and the end within the limit.
func TestMaxOutput(t *testing.T) {
	spec, cmd := start(t, `echo first; i=0; while [ $i -lt 2000 ]; do printf '%0100d\n' $i; i=$((i+1)); done; echo last >&2`, nil,
		func(s *Spec) { s.MaxOutput = 128 << 10 })
	e, log := end(t, spec, cmd)
	if !e.OutputTruncated || !strings.HasPrefix(log, "first\n") || !strings.HasSuffix(log, "last\n") || len(log) > 128<<10+200 {
		t.Errorf("truncated %v, log of %d bytes", e.OutputTruncated, len(log))
	}
}

// The result (the stream of claude -p) keeps its beginning and its end
// within the limit too, apart from the log.
func TestMaxOutputResult(t *testing.T) {
	spec, cmd := start(t, `echo first; i=0; while [ $i -lt 2000 ]; do printf '%0100d\n' $i; i=$((i+1)); done; echo last; echo warning >&2`, nil,
		func(s *Spec) { s.Result, s.MaxOutput = filepath.Join(s.Dir, "7.jsonl"), 128<<10 })
	e, log := end(t, spec, cmd)
	b, _ := os.ReadFile(spec.Result)
	res := string(b)
	if e.OutputTruncated || log != "warning\n" {
		t.Errorf("truncated %v, log %q", e.OutputTruncated, log)
	}
	if !strings.HasPrefix(res, "first\n") || !strings.HasSuffix(res, "last\n") || !strings.Contains(res, " of output left out ") || len(res) > 128<<10+200 {
		t.Errorf("result of %d bytes", len(res))
	}
}

// A program that cannot start: why, and no exit code.
func TestStartFails(t *testing.T) {
	spec, cmd := start(t, "", nil, func(s *Spec) { s.Path, s.Args = "/no/such/program", []string{"/no/such/program"} })
	e, _ := end(t, spec, cmd)
	if e.Reason != ReasonFailed || e.ExitCode != nil || !strings.Contains(e.Error, "no such file") {
		t.Errorf("exit = %+v", e)
	}
}

// The supervisor is apart from its parent: a session of its own, which the
// stop of the parent's process group does not reach.
func TestDetached(t *testing.T) {
	spec, cmd := start(t, `sleep 5`, nil, nil)
	waitFor(t, "the lock", func() bool { return Alive(spec.Log) })
	sid, err := getsid(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if sid != cmd.Process.Pid {
		t.Errorf("session %d, want its own (%d)", sid, cmd.Process.Pid)
	}
}

// On Linux, a process whose supervisor is killed is killed too.
func TestSupervisorKilled(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Pdeathsig is Linux only")
	}
	spec, cmd := start(t, `sleep 30`, nil, nil)
	waitFor(t, "the process", func() bool { return started(spec.Log) })
	l, err := ReadLock(spec.Log)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Process.Kill()
	cmd.Wait()
	waitFor(t, "the process to end", func() bool { return syscall.Kill(l.Group, 0) != nil })
	if _, err := ReadExit(spec.Log); err == nil {
		t.Error("an exit file from a killed supervisor")
	}
}

func getsid(pid int) (int, error) {
	sid, _, errno := syscall.RawSyscall(syscall.SYS_GETSID, uintptr(pid), 0, 0)
	if errno != 0 {
		return 0, errno
	}
	return int(sid), nil
}
