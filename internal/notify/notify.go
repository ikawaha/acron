// Package notify tells the user of the failures of jobs: it decides which
// runs are worth telling of, records them as events, shows them as
// notifications of the OS, and runs the notify commands on them.
package notify

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// DefaultRepeat is how often a job that keeps failing is told of again.
const DefaultRepeat = 24 * time.Hour

// Notifier decides which runs to tell of and tells of them.
type Notifier struct {
	Store  *store.Store
	Log    *slog.Logger
	Repeat time.Duration // 0: tell of failures once, when they begin
	Lang   string        // of the notifications: "ja" or "en"
	// Missed tells of missed times (store.EventMissed) by notifications
	// and the command too; they are recorded as events anyway.
	Missed bool
	// Show shows a notification of the OS; nil for none. ShowOS by default.
	Show func(title, subtitle, message string) error
	Now  func() time.Time

	// The notify commands, which Start starts running.
	Command        string        // notify.command of config.yaml; empty for none
	Home           string        // the directory the command of config.yaml runs in
	BaseURL        string        // of the dashboard, for ACRON_URL
	CommandTimeout time.Duration // 0 for DefaultCommandTimeout
	commands       chan store.Event
}

func (n *Notifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

// RunFinished tells of a run that finished, if it is worth it: the first of
// failures in a row, a reminder when they go on for Repeat, and a success
// after failures that were told of. before is the failures of the job before
// the run.
func (n *Notifier) RunFinished(ctx context.Context, j *store.Job, run *store.Run, before store.FailureState) {
	if j.Quiet {
		return
	}
	if run.Status == store.StatusSuccess && len(run.DeniedCalls) > 0 {
		n.denied(ctx, j, run)
	}
	now := n.now()
	e := &store.Event{JobID: j.ID, JobName: j.Name, RunID: run.ID, Status: run.Status, Error: run.Error, ErrorKind: run.ErrorKind}
	switch {
	case run.Failed():
		e.Failures = before.Failures + 1
		switch {
		case before.NotifiedAt == nil:
			e.Kind = store.EventFailed // the first, or failures not told of yet
		case n.Repeat > 0 && now.Sub(*before.NotifiedAt) >= n.Repeat:
			e.Kind = store.EventStillFailing
		default:
			return
		}
		if err := n.Store.SetNotified(ctx, j.ID, &now); err != nil {
			n.Log.Error("record notified", "job", j.Name, "err", err)
		}
	case run.Status == store.StatusSuccess && before.NotifiedAt != nil:
		e.Kind, e.Failures = store.EventRecovered, before.Failures
		if err := n.Store.SetNotified(ctx, j.ID, nil); err != nil {
			n.Log.Error("record notified", "job", j.Name, "err", err)
		}
	default:
		return
	}
	e.At = now
	if err := n.Store.AddEvent(ctx, e); err != nil {
		n.Log.Error("record event", "job", j.Name, "kind", e.Kind, "err", err)
	}
}

// finishedStatuses are the statuses of the runs that ended by themselves,
// whose denied calls tell what the run before was denied.
var finishedStatuses = []string{store.StatusSuccess, store.StatusFailed, store.StatusTimeout, store.StatusDenied}

// denied records an event for a run that succeeded with tools denied
// (on_denied: warn), when it had calls denied that the run of the job
// before it had not: once, rather than at each run, until what is denied
// changes.
func (n *Notifier) denied(ctx context.Context, j *store.Job, run *store.Run) {
	prev, _, err := n.Store.PageRuns(ctx, j.ID, finishedStatuses, run.ID, 1)
	if err != nil {
		n.Log.Error("read the run before", "job", j.Name, "err", err)
		return
	}
	if len(prev) > 0 && !slices.ContainsFunc(run.DeniedCalls, func(c string) bool { return !slices.Contains(prev[0].DeniedCalls, c) }) {
		return
	}
	e := &store.Event{Kind: store.EventDenied, JobID: j.ID, JobName: j.Name, RunID: run.ID, Status: run.Status,
		Error: strings.Join(run.DeniedCalls, ", "), At: n.now()}
	if err := n.Store.AddEvent(ctx, e); err != nil {
		n.Log.Error("record event", "job", j.Name, "kind", e.Kind, "err", err)
	}
}

// RunStarted tells of a run that started its process, when its job asks for
// it (notify_on: started). It is told of, not recorded as an event.
func (n *Notifier) RunStarted(j *store.Job, run *store.Run) {
	if j.Quiet || !slices.Contains(j.NotifyOn, store.EventStarted) {
		return
	}
	n.Notify(store.Event{Kind: store.EventStarted, JobID: j.ID, JobName: j.Name, RunID: run.ID, Status: store.StatusRunning, Attempt: run.Attempt, LogPath: run.LogPath, At: n.now()})
}

// RunEnded tells of a run that ended, each attempt of a retry, when its job
// asks for it (notify_on: finished). A run that did not run its process
// (skipped, no items) and one the daemon stopped (aborted) are not told of.
// It is told of, not recorded as an event.
func (n *Notifier) RunEnded(j *store.Job, run *store.Run) {
	if j.Quiet || !slices.Contains(j.NotifyOn, store.EventFinished) {
		return
	}
	switch run.Status {
	case store.StatusSkipped, store.StatusNoItems, store.StatusAborted, store.StatusPending, store.StatusRunning:
		return
	}
	n.Notify(store.Event{Kind: store.EventFinished, JobID: j.ID, JobName: j.Name, RunID: run.ID, Status: run.Status, ErrorKind: run.ErrorKind, Attempt: run.Attempt, At: n.now()})
}

// Notify shows an event as a notification of the OS, and has the notify
// command run on it, once Start started them. It is the listener of the
// store's events (store.OnEvent).
func (n *Notifier) Notify(e store.Event) {
	if e.Kind == store.EventMissed && !n.Missed {
		return
	}
	// A tool denied to a run that did not fail is for the dashboard and the
	// agents to see, not worth a notification.
	if e.Kind == store.EventDenied {
		return
	}
	if n.commands != nil {
		select {
		case n.commands <- e:
		default:
			n.Log.Warn("too many events wait for the notify command; dropped one", "event", e.ID, "kind", e.Kind, "job", e.JobName)
		}
	}
	if n.Show == nil {
		return
	}
	go func() { // a notification is best effort, and need not hold up the store
		if err := n.Show("acron", e.JobName, Text(e, n.Lang)); err != nil {
			n.Log.Warn("show notification", "event", e.ID, "err", err)
		}
	}()
}

// Text tells an event in a line, in lang ("ja" or "en"). It does not hold the
// error of the run, which may hold text from outside.
func Text(e store.Event, lang string) string {
	ja := lang == "ja"
	pick := func(j, en string) string {
		if ja {
			return j
		}
		return en
	}
	status := statusText(e.Status, ja)
	switch e.Kind {
	case store.EventFailed:
		if e.Failures > 1 {
			return pick(fmt.Sprintf("%s（%d 回連続）", status, e.Failures), fmt.Sprintf("%s (%d in a row)", status, e.Failures))
		}
		return status
	case store.EventStillFailing:
		return pick(fmt.Sprintf("失敗が続いています（%d 回連続、最後は%s）", e.Failures, status),
			fmt.Sprintf("still failing (%d in a row, last %s)", e.Failures, status))
	case store.EventRecovered:
		return pick(fmt.Sprintf("回復しました（%d 回の失敗のあと成功）", e.Failures),
			fmt.Sprintf("recovered (succeeded after %s)", plural(e.Failures, "failure")))
	case store.EventBlocked:
		// The error is the reason the scheduler tells, not text from outside.
		return pick("起動できません: "+e.Error, "cannot start: "+e.Error)
	case store.EventSlow:
		// The error is what the scheduler tells of the run, in the language
		// of the daemon.
		return e.Error
	case store.EventFileError:
		return pick("ファイルを使えません", "the file cannot be used")
	case store.EventDenied:
		return pick("ツールが拒否されました（実行は成功）", "tools were denied (the run succeeded)")
	case store.EventStarted:
		if e.Attempt > 1 {
			return pick(fmt.Sprintf("始まりました（%d 回目の試行）", e.Attempt), fmt.Sprintf("started (attempt %d)", e.Attempt))
		}
		return pick("始まりました", "started")
	case store.EventFinished:
		t := pick("終わりました: "+statusText(e.Status, ja), "ended: "+statusText(e.Status, ja))
		if e.Attempt > 1 {
			t += pick(fmt.Sprintf("（%d 回目の試行）", e.Attempt), fmt.Sprintf(" (attempt %d)", e.Attempt))
		}
		return t
	case store.EventMissed:
		if e.Missed != nil {
			return missedText(*e.Missed, e.At, ja)
		}
	}
	return e.Kind
}

// missedText tells what the jobs missed, in a line.
func missedText(m store.Missed, at time.Time, ja bool) string {
	since := m.Since.Local()
	when := since.Format("15:04")
	if y, mo, d := since.Date(); at.IsZero() || y != at.Local().Year() || mo != at.Local().Month() || d != at.Local().Day() {
		when = since.Format("01-02 15:04")
	}
	if ja {
		why := "マシンがスリープしていたか、時計が進んだためです"
		if m.AfterStart {
			why = "デーモンが止まっていたためです"
		}
		t := fmt.Sprintf("%s 以降、予定の時刻に実行できなかったジョブが %d 件あります。%s。", when, m.Jobs, why)
		switch {
		case m.Skipped == 0:
			t += "何回分であっても、それぞれ 1 回だけ振替実行します"
		case m.Ran == 0:
			t += "どれも catch_up が skip なので、振替実行しません"
		default:
			t += fmt.Sprintf("%d 件は何回分であっても 1 回だけ振替実行し、%d 件は catch_up が skip なので振替実行しません", m.Ran, m.Skipped)
		}
		return t
	}
	why := "the machine slept, or its clock moved on"
	if m.AfterStart {
		why = "the daemon was not running"
	}
	t := fmt.Sprintf("%s missed times of their schedules since %s: ", plural(m.Jobs, "job"), when)
	switch {
	case m.Skipped == 0:
		t += "each runs once"
	case m.Ran == 0:
		t += "all were skipped"
	default:
		t += fmt.Sprintf("%d run once, %d skipped", m.Ran, m.Skipped)
	}
	return t + " (" + why + ")"
}

// plural is n with the noun, in the plural but for one.
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func statusText(status string, ja bool) string {
	m := map[string][2]string{
		store.StatusFailed:  {"失敗", "failed"},
		store.StatusTimeout: {"タイムアウト", "timed out"},
		store.StatusDenied:  {"ツールが拒否されました", "a tool was denied"},
		store.StatusSuccess: {"成功", "succeeded"},
		store.StatusStopped: {"中止", "stopped"},
	}
	t, ok := m[status]
	if !ok {
		t = m[store.StatusFailed]
	}
	if ja {
		return t[0]
	}
	return t[1]
}

// ShowOS shows a notification of the OS: on macOS with osascript, on Linux
// with notify-send when it is there. Other systems show none.
func ShowOS(title, subtitle, message string) error {
	switch runtime.GOOS {
	case "darwin":
		script := fmt.Sprintf("display notification %s with title %s subtitle %s",
			appleString(message), appleString(title), appleString(subtitle))
		return exec.Command("osascript", "-e", script).Run()
	case "linux":
		path, err := exec.LookPath("notify-send")
		if err != nil {
			return nil // nothing to show it with
		}
		return exec.Command(path, "--app-name=acron", title+": "+subtitle, message).Run()
	}
	return nil
}

// appleString quotes s as an AppleScript string.
func appleString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
