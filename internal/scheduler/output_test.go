package scheduler

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ikawaha/acron/internal/store"
)

func TestCapWriter(t *testing.T) {
	open := func(t *testing.T, before string) *os.File {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(t.TempDir(), "log"), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		f.WriteString(before)
		return f
	}
	read := func(t *testing.T, f *os.File) string {
		t.Helper()
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	t.Run("within the limit", func(t *testing.T) {
		f := open(t, "")
		w := newCapWriter(f, 1<<20)
		w.Write([]byte("hello\n"))
		w.Write([]byte("world\n"))
		w.Close()
		if got := read(t, f); got != "hello\nworld\n" || w.Truncated() {
			t.Errorf("log = %q, truncated %v", got, w.Truncated())
		}
	})

	t.Run("past the limit", func(t *testing.T) {
		const limit = 256 << 10
		f := open(t, "")
		w := newCapWriter(f, limit)
		w.Write([]byte("BEGIN\n"))
		chunk := bytes.Repeat([]byte("x"), 4096)
		for range 1000 { // about 4 MiB, in writes of all sizes
			w.Write(chunk)
			w.Write([]byte("y"))
		}
		w.Write([]byte("\nEND\n"))
		w.Close()
		got := read(t, f)
		if !strings.HasPrefix(got, "BEGIN\n") || !strings.HasSuffix(got, "\nEND\n") || !w.Truncated() {
			t.Errorf("log begins %q, ends %q, truncated %v", got[:10], got[len(got)-10:], w.Truncated())
		}
		if !strings.Contains(got, "MiB of output left out") {
			t.Errorf("no line tells what was left out")
		}
		if len(got) > limit+200 {
			t.Errorf("log is %d bytes, over the limit %d", len(got), limit)
		}
		// What was kept and what was left out add up to what was written.
		written := len("BEGIN\n") + 1000*4097 + len("\nEND\n")
		if int64(len(got))-int64(len(lineLeftOut(got)))+w.omitted != int64(written) {
			t.Errorf("kept %d and left out %d of %d bytes", len(got)-len(lineLeftOut(got)), w.omitted, written)
		}
	})

	t.Run("after the check", func(t *testing.T) {
		// The check of the run wrote first: the run has the rest of the room,
		// half for its beginning, and at least minTail for its end.
		f := open(t, strings.Repeat("c", 200<<10))
		w := newCapWriter(f, 256<<10)
		w.Write(bytes.Repeat([]byte("r"), 1<<20))
		w.Close()
		if got := read(t, f); len(got) > 200<<10+28<<10+minTail+200 || !strings.HasSuffix(got, "rrr") || !w.Truncated() {
			t.Errorf("log is %d bytes, truncated %v", len(got), w.Truncated())
		}
	})
}

// lineLeftOut is the line a capWriter writes for what it left out.
func lineLeftOut(log string) string {
	i := strings.Index(log, "\n== ")
	if i < 0 {
		return ""
	}
	j := strings.Index(log[i+1:], "==\n")
	return log[i : i+1+j+3]
}

func TestRunnerMaxOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	dir := t.TempDir()
	r := &Runner{LogDir: dir, MaxOutput: 128 << 10}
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
