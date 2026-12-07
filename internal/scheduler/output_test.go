package scheduler

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/ikawaha/acron/internal/store"
)

func TestRunnerMaxOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	for name, supervisor := range supervisors() {
		t.Run(name, func(t *testing.T) { testRunnerMaxOutput(t, supervisor) })
	}
}

func testRunnerMaxOutput(t *testing.T, supervisor string) {
	dir := t.TempDir()
	r := &Runner{LogDir: dir, MaxOutput: 128 << 10, Supervisor: supervisor}
	j := &store.Job{ID: 1, Name: "loud", Kind: store.KindCommand, Workdir: dir, TimeoutSec: 60,
		Command: `echo first; i=0; while [ $i -lt 2000 ]; do printf '%0100d\n' $i; i=$((i+1)); done; echo last >&2; exit 3`}
	run := &store.Run{ID: 7, JobID: 1}
	r.Run(context.Background(), j, run, nil)
	b, err := os.ReadFile(run.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(b)
	if !strings.HasPrefix(log, "first\n") || !strings.HasSuffix(log, "last\n") || !run.OutputTruncated {
		t.Errorf("log of %d bytes, truncated %v", len(log), run.OutputTruncated)
	}
	if len(log) > 128<<10+200 {
		t.Errorf("log is %d bytes", len(log))
	}
	// The process is not stopped: it ends as it would.
	if run.Status != store.StatusFailed || run.ExitCode == nil || *run.ExitCode != 3 {
		t.Errorf("status %s, exit code %v", run.Status, run.ExitCode)
	}
}
