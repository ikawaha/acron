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
		{store.Event{Kind: store.EventStarted, Attempt: 1}, "始まりました", "started"},
		{store.Event{Kind: store.EventStarted, Attempt: 2}, "始まりました（2 回目の試行）", "started (attempt 2)"},
		{store.Event{Kind: store.EventFinished, Status: store.StatusSuccess, Attempt: 1}, "終わりました: 成功", "ended: succeeded"},
		{store.Event{Kind: store.EventFinished, Status: store.StatusStopped, Attempt: 3}, "終わりました: 中止（3 回目の試行）", "ended: stopped (attempt 3)"},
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
			ja: "06:00 以降、予定の時刻に実行できなかったジョブが 12 件あります。マシンがスリープしていたか、時計が進んだためです。9 件は何回分であっても 1 回だけ振替実行し、3 件は catch_up が skip なので振替実行しません",
			en: "12 jobs missed times of their schedules since 06:00: 9 run once, 3 skipped (the machine slept, or its clock moved on)"},
		{m: store.Missed{Jobs: 1, Ran: 1, Since: since, AfterStart: true},
			ja: "06:00 以降、予定の時刻に実行できなかったジョブが 1 件あります。デーモンが止まっていたためです。何回分であっても、それぞれ 1 回だけ振替実行します",
			en: "1 job missed times of their schedules since 06:00: each runs once (the daemon was not running)"},
		{m: store.Missed{Jobs: 2, Skipped: 2, Since: since.Add(-24 * time.Hour)},
			ja: "11-25 06:00 以降、予定の時刻に実行できなかったジョブが 2 件あります。マシンがスリープしていたか、時計が進んだためです。どれも catch_up が skip なので、振替実行しません",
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

// A job tells of its runs as they start and end when its notify_on says so;
// they are shown, not recorded as events.
func TestRunStartedEnded(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	shown := make(chan string, 10)
	n := &Notifier{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Lang: "en",
		Show: func(title, sub, msg string) error { shown <- sub + ": " + msg; return nil }}
	next := func() string {
		t.Helper()
		select {
		case got := <-shown:
			return got
		case <-time.After(200 * time.Millisecond):
			return ""
		}
	}
	both := &store.Job{ID: 1, Name: "both", NotifyOn: []string{store.EventStarted, store.EventFinished}}
	run := &store.Run{ID: 7, Attempt: 1, Status: store.StatusSuccess}
	n.RunStarted(both, run)
	if got := next(); got != "both: started" {
		t.Errorf("started: %q", got)
	}
	n.RunEnded(both, run)
	if got := next(); got != "both: ended: succeeded" {
		t.Errorf("finished: %q", got)
	}
	n.RunEnded(both, &store.Run{ID: 8, Attempt: 2, Status: store.StatusTimeout})
	if got := next(); got != "both: ended: timed out (attempt 2)" {
		t.Errorf("finished, attempt 2: %q", got)
	}
	// Not the runs that did not run, nor the ones the daemon stopped.
	for _, status := range []string{store.StatusSkipped, store.StatusNoItems, store.StatusAborted} {
		n.RunEnded(both, &store.Run{ID: 9, Status: status})
		if got := next(); got != "" {
			t.Errorf("told of a run %s: %q", status, got)
		}
	}
	// Only what the job asks for, and nothing for a quiet job.
	started := &store.Job{ID: 2, Name: "started", NotifyOn: []string{store.EventStarted}}
	n.RunEnded(started, run)
	none := &store.Job{ID: 3, Name: "none"}
	n.RunStarted(none, run)
	n.RunEnded(none, run)
	quiet := &store.Job{ID: 4, Name: "quiet", Quiet: true, NotifyOn: []string{store.EventStarted, store.EventFinished}}
	n.RunStarted(quiet, run)
	n.RunEnded(quiet, run)
	if got := next(); got != "" {
		t.Errorf("told of %q", got)
	}
	if es, err := st.Events(context.Background(), 0, time.Time{}, 100); err != nil || len(es) != 0 {
		t.Errorf("recorded %v, %v", es, err)
	}
}

// A run that succeeded with tools denied (on_denied: warn) is recorded as an
// event when it was denied calls the run before was not: once, not at each
// run. It is not shown as a notification.
func TestRunFinishedDenied(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	j := &store.Job{Name: "p", Schedule: schedule.MustParse("daily 09:00"), Kind: store.KindPrompt, Prompt: "hi",
		Workdir: t.TempDir(), TimeoutSec: 60, CatchUp: store.CatchUpOnce, Enabled: true}
	if j.ID, err = st.NewJobID(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.IndexJob(ctx, j, store.File{Path: "p.yaml"}); err != nil {
		t.Fatal(err)
	}
	shown := make(chan string, 10)
	n := &Notifier{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Lang: "en",
		Show: func(title, sub, msg string) error { shown <- msg; return nil }}
	st.OnEvent(n.Notify)
	finish := func(status string, calls ...string) {
		t.Helper()
		before, err := st.JobFailureState(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		r := &store.Run{JobID: j.ID, Trigger: store.TriggerSchedule, Status: store.StatusRunning, StartedAt: time.Now()}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		r.Status, r.DeniedCalls = status, calls
		if err := st.FinishRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		n.RunFinished(ctx, j, r, before)
	}
	finish(store.StatusSuccess, "Bash(git fetch origin)")                // new: told of
	finish(store.StatusSuccess, "Bash(git fetch origin)")                // the same: not
	finish(store.StatusSuccess, "Bash(git fetch origin)", "WebFetch(x)") // a new call: told of
	finish(store.StatusSuccess, "WebFetch(x)")                           // fewer: not
	finish(store.StatusSuccess)                                          // none: not
	finish(store.StatusSuccess, "WebFetch(x)")                           // again after none: told of
	finish(store.StatusStopped, "Edit(/w/a.go)")                         // stopped: not
	events, err := st.Events(ctx, 0, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		if e.Kind != store.EventDenied || !strings.Contains(Text(e, "en"), "denied") {
			t.Errorf("event %+v", e)
		}
		got = append(got, e.Error)
	}
	want := []string{"Bash(git fetch origin)", "Bash(git fetch origin), WebFetch(x)", "WebFetch(x)"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	select {
	case msg := <-shown:
		t.Errorf("shown %q", msg)
	case <-time.After(200 * time.Millisecond):
	}
}
