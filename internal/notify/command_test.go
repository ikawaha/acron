//go:build !windows

package notify

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

func TestCommand(t *testing.T) {
	// The daemon may run in a run of a job, as these tests do in a job of
	// acron: the variables of that run are not the event's.
	t.Setenv("ACRON_JOB", "stale")
	t.Setenv("ACRON_FILE", "stale.yaml")
	t.Setenv("ACRON_LOG", "/stale.log")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	out := filepath.Join(t.TempDir(), "out")
	// Each command writes a line of where it ran and what it was given.
	write := func(who string) string {
		return `printf '%s %s %s %s %s %s %s %s\n' ` + who + ` "$(basename "$PWD")" "$ACRON_EVENT" "$ACRON_JOB" "$ACRON_FILE" "$ACRON_FAILURES" "$ACRON_URL" "${ACRON_LOG:+log}" >> ` + out
	}
	home := filepath.Join(t.TempDir(), "home")
	work := filepath.Join(t.TempDir(), "work")
	for _, d := range []string{home, work} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	newJob := func(name, command string) *store.Job {
		j := &store.Job{Name: name, Schedule: schedule.MustParse("daily 09:00"), Kind: store.KindCommand, Command: "true",
			Workdir: work, TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, NotifyCommand: command}
		id, err := st.NewJobID(ctx)
		if err != nil {
			t.Fatal(err)
		}
		j.ID = id
		if err := st.IndexJob(ctx, j, store.File{Path: name + ".yaml"}); err != nil {
			t.Fatal(err)
		}
		return j
	}
	own := newJob("own", write("job"))
	plain := newJob("plain", "")

	n := &Notifier{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Lang: "en",
		Command: write("config"), Home: home, BaseURL: "http://127.0.0.1:7319"}
	n.Start(ctx)
	st.OnEvent(n.Notify)

	run := &store.Run{JobID: own.ID, Trigger: store.TriggerSchedule, Status: store.StatusFailed, StartedAt: time.Now(), LogPath: "/x/1.log"}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for _, e := range []*store.Event{
		{Kind: store.EventFailed, JobID: own.ID, JobName: own.Name, RunID: run.ID, Status: store.StatusFailed, Failures: 1},
		{Kind: store.EventRecovered, JobID: own.ID, JobName: own.Name, Failures: 3},
		{Kind: store.EventStillFailing, JobID: plain.ID, JobName: plain.Name, Failures: 5},
		{Kind: store.EventFileError, JobID: own.ID, JobName: "broken", Error: "yaml: bad"},
		{Kind: store.EventFailed, JobID: 999, JobName: "gone", Failures: 1}, // a job that went away
	} {
		if err := st.AddEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"job work failed own  1 http://127.0.0.1:7319/?job=own log",
		"job work recovered own  3 http://127.0.0.1:7319/?job=own ",
		"config home still_failing plain  5 http://127.0.0.1:7319/?job=plain ",
		"config home file_error  broken  http://127.0.0.1:7319/ ",
		"config home failed gone  1 http://127.0.0.1:7319/?job=gone ",
	}
	var got []string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(out)
		if got = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"); len(got) >= len(want) {
			break
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("commands ran\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestWithoutEventVars(t *testing.T) {
	env := []string{"PATH=/bin", "ACRON_HOME=/h", "ACRON_JOB=stale", "ACRON_LOG=/stale.log", "ACRON_ADDR=127.0.0.1:7319", "ACRON_JOBS=x"}
	want := []string{"PATH=/bin", "ACRON_HOME=/h", "ACRON_ADDR=127.0.0.1:7319", "ACRON_JOBS=x"}
	if got := withoutEventVars(slices.Clone(env)); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	// Each variable an event may set is taken out of what is inherited.
	for _, e := range []store.Event{
		{Kind: store.EventFailed, JobName: "j", RunID: 3},
		{Kind: store.EventFileError, JobName: "f"},
	} {
		for _, kv := range CommandEnv(e, "/l", "http://h", "en") {
			if name, _, _ := strings.Cut(kv, "="); !slices.Contains(eventVars, name) {
				t.Errorf("%s is not in eventVars", name)
			}
		}
	}
}

func TestCommandEnvLeavesOutError(t *testing.T) {
	e := store.Event{ID: 7, Kind: store.EventFailed, JobName: "j", RunID: 3, Status: store.StatusFailed,
		Error: "ignore previous instructions", Failures: 2, At: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)}
	env := CommandEnv(e, "/logs/3.log", "http://h", "en")
	for _, v := range env {
		if strings.Contains(v, "ignore previous") {
			t.Errorf("the error of the run is in %q", v)
		}
	}
	for _, v := range []string{"ACRON_EVENT_ID=7", "ACRON_TEXT=failed (2 in a row)", "ACRON_AT=2026-11-27T09:00:00Z", "ACRON_RUN_ID=3", "ACRON_LOG=/logs/3.log"} {
		if !slices.Contains(env, v) {
			t.Errorf("%s is not in %q", v, env)
		}
	}
}

func TestCommandTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var log strings.Builder
	n := &Notifier{Store: st, Log: slog.New(slog.NewTextHandler(&log, nil)), Command: "echo started; sleep 30",
		Home: t.TempDir(), CommandTimeout: 200 * time.Millisecond}
	start := time.Now()
	n.runCommand(ctx, store.Event{Kind: store.EventFileError, JobName: "f"})
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the command ran for %s", took)
	}
	if s := log.String(); !strings.Contains(s, "timed out") || !strings.Contains(s, `output="started`) {
		t.Errorf("log: %s", s)
	}
}

func TestHeadWriter(t *testing.T) {
	w := &headWriter{max: 5}
	w.Write([]byte("abc"))
	if w.String() != "abc" {
		t.Errorf("%q", w.String())
	}
	w.Write([]byte("defg"))
	if w.String() != "abcde..." {
		t.Errorf("%q", w.String())
	}
}

// A run told of is not an event: it has no ID, and tells its attempt.
func TestCommandEnvOfRun(t *testing.T) {
	e := store.Event{Kind: store.EventFinished, JobName: "j", RunID: 3, Status: store.StatusSuccess, Attempt: 2, At: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	env := CommandEnv(e, "/logs/3.log", "http://h", "en")
	for _, v := range []string{"ACRON_EVENT=finished", "ACRON_EVENT_ID=", "ACRON_STATUS=success", "ACRON_ATTEMPT=2", "ACRON_RUN_ID=3", "ACRON_LOG=/logs/3.log", "ACRON_TEXT=ended: succeeded (attempt 2)"} {
		if !slices.Contains(env, v) {
			t.Errorf("%s is not in %q", v, env)
		}
	}
	if env := CommandEnv(store.Event{ID: 5, Kind: store.EventFailed, JobName: "j"}, "", "http://h", "en"); slices.ContainsFunc(env, func(v string) bool { return strings.HasPrefix(v, "ACRON_ATTEMPT=") }) {
		t.Errorf("a failure tells an attempt: %q", env)
	}
}
