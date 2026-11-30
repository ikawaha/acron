package notify

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

func TestRunFinished(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	newJob := func(name string, quiet bool) *store.Job {
		j := &store.Job{Name: name, Schedule: schedule.MustParse("daily 09:00"), Kind: store.KindCommand, Command: "true",
			Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true, Quiet: quiet}
		id, err := st.NewJobID(ctx)
		if err != nil {
			t.Fatal(err)
		}
		j.ID = id
		if err := st.IndexJob(ctx, j, store.File{Path: name + ".yaml"}); err != nil {
			t.Fatal(err)
		}
		if err := st.SetJobState(ctx, id, true, nil); err != nil {
			t.Fatal(err)
		}
		return j
	}
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	n := &Notifier{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Repeat: 24 * time.Hour, Lang: "en",
		Now: func() time.Time { return now }}
	// finish records a run as the scheduler does, and tells the notifier.
	finish := func(j *store.Job, status string) {
		t.Helper()
		before, err := st.JobFailureState(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		r := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusRunning, StartedAt: now}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		r.Status = status
		if err := st.FinishRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		n.RunFinished(ctx, j, r, before)
	}
	kinds := func() []string {
		t.Helper()
		events, err := st.Events(ctx, 0, time.Time{}, 100)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range events {
			out = append(out, e.JobName+":"+e.Kind+":"+Text(e, "en"))
		}
		return out
	}

	j := newJob("j", false)
	finish(j, store.StatusSuccess) // nothing to tell
	finish(j, store.StatusFailed)  // failed, 1
	finish(j, store.StatusTimeout) // within 24h: nothing
	finish(j, store.StatusStopped) // not a failure: nothing
	now = now.Add(25 * time.Hour)  //
	finish(j, store.StatusDenied)  // still failing, 3
	finish(j, store.StatusFailed)  // nothing
	finish(j, store.StatusSuccess) // recovered after 4
	finish(j, store.StatusSuccess) // nothing
	q := newJob("q", true)
	finish(q, store.StatusFailed) // quiet: nothing
	want := []string{
		"j:failed:failed",
		"j:still_failing:still failing (3 in a row, last a tool was denied)",
		"j:recovered:recovered (succeeded after 4 failures)",
	}
	if got := kinds(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Without reminders, failures are told of once until they are over.
	n.Repeat = 0
	k := newJob("k", false)
	finish(k, store.StatusFailed)
	now = now.Add(48 * time.Hour)
	finish(k, store.StatusFailed)
	got := kinds()
	if len(got) != 4 || got[3] != "k:failed:failed" {
		t.Errorf("no repeat: %v", got)
	}

	// The store's listener shows them.
	shown := make(chan string, 10)
	n.Show = func(title, sub, msg string) error { shown <- title + "/" + sub + "/" + msg; return nil }
	st.OnEvent(n.Notify)
	finish(k, store.StatusSuccess)
	select {
	case got := <-shown:
		if got != "acron/k/recovered (succeeded after 2 failures)" {
			t.Errorf("shown %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Error("nothing shown")
	}
}

func TestText(t *testing.T) {
	for _, c := range []struct {
		e      store.Event
		ja, en string
	}{
		{store.Event{Kind: store.EventFailed, Status: store.StatusFailed, Failures: 1}, "失敗", "failed"},
		{store.Event{Kind: store.EventFailed, Status: store.StatusTimeout, Failures: 3}, "タイムアウト（3 回連続）", "timed out (3 in a row)"},
		{store.Event{Kind: store.EventFileError, Error: "secret text"}, "ファイルを使えません", "the file cannot be used"},
	} {
		if got := Text(c.e, "ja"); got != c.ja {
			t.Errorf("ja: %q, want %q", got, c.ja)
		}
		if got := Text(c.e, "en"); got != c.en {
			t.Errorf("en: %q, want %q", got, c.en)
		}
	}
}

func TestAppleString(t *testing.T) {
	if got := appleString(`say "hi" \ bye`); got != `"say \"hi\" \\ bye"` {
		t.Errorf("got %s", got)
	}
}

func TestMissedText(t *testing.T) {
	at := time.Date(2026, 11, 26, 9, 0, 30, 0, time.Local)
	since := time.Date(2026, 11, 26, 6, 0, 0, 0, time.Local)
	for _, c := range []struct {
		m        store.Missed
		ja, en   string
		yesterAt bool
	}{
		{m: store.Missed{Jobs: 12, Ran: 9, Skipped: 3, Since: since},
			ja: "取りこぼし: 12 のジョブ（06:00 から）。9 は 1 回ずつ実行、3 はスキップ。マシンがスリープしていたか、時計が進んだため",
			en: "12 jobs missed times of their schedules since 06:00: 9 run once, 3 skipped (the machine slept, or its clock moved on)"},
		{m: store.Missed{Jobs: 1, Ran: 1, Since: since, AfterStart: true},
			ja: "取りこぼし: 1 のジョブ（06:00 から）。1 回ずつ実行します。デーモンが止まっていたため",
			en: "1 job missed times of their schedules since 06:00: each runs once (the daemon was not running)"},
		{m: store.Missed{Jobs: 2, Skipped: 2, Since: since.Add(-24 * time.Hour)},
			ja: "取りこぼし: 2 のジョブ（11-25 06:00 から）。どれもスキップしました。マシンがスリープしていたか、時計が進んだため",
			en: "2 jobs missed times of their schedules since 11-25 06:00: all were skipped (the machine slept, or its clock moved on)"},
	} {
		e := store.Event{Kind: store.EventMissed, Missed: &c.m, At: at}
		if got := Text(e, "ja"); got != c.ja {
			t.Errorf("ja:\n got %q\nwant %q", got, c.ja)
		}
		if got := Text(e, "en"); got != c.en {
			t.Errorf("en:\n got %q\nwant %q", got, c.en)
		}
	}
	if got := Text(store.Event{Kind: store.EventRecovered, Failures: 1}, "en"); got != "recovered (succeeded after 1 failure)" {
		t.Errorf("recovered after one: %q", got)
	}
}

func TestNotifyMissed(t *testing.T) {
	shown := make(chan string, 10)
	n := &Notifier{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Lang: "en",
		Show: func(title, sub, msg string) error { shown <- msg; return nil }}
	e := store.Event{Kind: store.EventMissed, Missed: &store.Missed{Jobs: 1, Ran: 1, Since: time.Now()}, At: time.Now()}
	n.Notify(e)
	select {
	case got := <-shown:
		t.Errorf("missed times shown by default: %q", got)
	case <-time.After(200 * time.Millisecond):
	}
	n.Missed = true
	n.Notify(e)
	select {
	case got := <-shown:
		if !strings.Contains(got, "missed") {
			t.Errorf("shown %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Error("missed times not shown with notify.missed")
	}
}
