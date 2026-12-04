package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/store"
)

func newTestService(t *testing.T, now time.Time) (*Service, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sched := scheduler.New(st, &scheduler.Runner{LogDir: filepath.Join(dir, "logs"), Log: log}, log)
	jobs := filepath.Join(dir, "jobs")
	if err := os.Mkdir(jobs, 0o700); err != nil {
		t.Fatal(err)
	}
	s := New(st, catalog.New(jobs, filepath.Join(dir, "groups"), st, log), sched, Options{LogDir: filepath.Join(dir, "logs")})
	s.now = func() time.Time { return now }
	return s, st
}

// apiSchedule is a schedule as a client gives it, from its short form.
func apiSchedule(v string) *genjobs.Schedule { return toSchedule(schedule.MustParse(v)) }

func onceSpec(t *testing.T, expr string) *genjobs.JobSpec {
	return &genjobs.JobSpec{
		Name: "once", Schedule: apiSchedule(expr), Kind: store.KindCommand, Command: ptr("true"), Workdir: t.TempDir(),
		TimeoutMinutes: 30, CatchUp: store.CatchUpOnce,
	}
}

func ptr[T any](v T) *T { return &v }

func isBadRequest(err error) bool {
	var se interface{ GoaErrorName() string }
	return errors.As(err, &se) && se.GoaErrorName() == "bad_request"
}

func TestCreateOnce(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	ctx := context.Background()

	t.Run("in the future", func(t *testing.T) {
		s, _ := newTestService(t, now)
		j, err := s.Create(ctx, onceSpec(t, "@once 2026-11-27 10:00"))
		if err != nil {
			t.Fatal(err)
		}
		if j.Schedule.Type != schedule.Once || j.Schedule.At[0] != "2026-11-27T10:00" || j.ScheduleSource != nil {
			t.Errorf("schedule = %+v, want the canonical form", j.Schedule)
		}
		if j.NextRunAt == nil || *j.NextRunAt != formatTime(time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local)) {
			t.Errorf("next run = %v", j.NextRunAt)
		}
	})

	for _, paused := range []bool{false, true} {
		s, _ := newTestService(t, now)
		spec := onceSpec(t, "@once 2026-11-26T11:00")
		spec.Paused = paused
		if _, err := s.Create(ctx, spec); !isBadRequest(err) {
			t.Errorf("passed time, paused=%v: err = %v, want bad_request", paused, err)
		}
	}
}

func TestOnceState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	ctx := context.Background()
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local)
	s, st := newTestService(t, at.Add(-time.Hour))
	spec := onceSpec(t, "@once 2026-11-27T10:00")
	spec.Command = ptr("exit 1")
	if _, err := s.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	j, _ := st.GetJobByName(ctx, "once")

	// The run on schedule fails: the job is paused, and failing.
	record := func(trigger, status string) {
		t.Helper()
		r := &store.Run{JobID: j.ID, Trigger: trigger, Status: status, StartedAt: at}
		var err error
		if trigger == store.TriggerManual {
			err = st.CreateRun(ctx, r)
		} else {
			err = st.CreateRunAndAdvance(ctx, r, nil) // the once schedule ends: the job is paused
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	s.now = func() time.Time { return at.Add(time.Minute) }
	record(store.TriggerSchedule, store.StatusFailed)
	state := func() string {
		t.Helper()
		got, err := s.Get(ctx, &genjobs.GetPayload{Name: "once", Runs: 1})
		if err != nil {
			t.Fatal(err)
		}
		return got.Job.State
	}
	if got := state(); got != stateFailing {
		t.Errorf("after a failed run: state = %s, want failing", got)
	}

	// It cannot be resumed: its time has passed.
	if _, err := s.Resume(ctx, &genjobs.ResumePayload{Name: "once"}); !isBadRequest(err) {
		t.Errorf("resume: err = %v, want bad_request", err)
	}

	// Run again by hand, it succeeds: done.
	record(store.TriggerManual, store.StatusSuccess)
	if got := state(); got != stateDone {
		t.Errorf("after a manual run: state = %s, want done", got)
	}

	// A new time, then resume: it is scheduled again.
	if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "once", Schedule: apiSchedule("@once 2026-11-28T10:00")}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Resume(ctx, &genjobs.ResumePayload{Name: "once"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.NextRunAt == nil || got.State == stateDone {
		t.Errorf("after a new time: %+v", got)
	}
}

func TestSchedule(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local) // Thursday
	s, _ := newTestService(t, now)
	s.lang = schedule.Ja
	spec := onceSpec(t, "daily 09:00")
	spec.Name = "report"
	spec.Schedule = &genjobs.Schedule{Type: "weekly", Days: []string{"fri", "mon"}, At: []string{"9:00"}}
	j, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, hour int) string { return formatTime(time.Date(2026, 11, day, hour, 0, 0, 0, time.Local)) }
	if j.ScheduleText != "毎週 月・金 9:00" || j.Schedule.At[0] != "09:00" || j.Schedule.Days[0] != "mon" {
		t.Errorf("schedule = %+v, %q", j.Schedule, j.ScheduleText)
	}
	if want := []string{at(27, 9), at(30, 9), formatTime(time.Date(2026, 12, 4, 9, 0, 0, 0, time.Local))}; !slices.Equal(j.NextRuns, want) {
		t.Errorf("next runs = %v, want %v", j.NextRuns, want)
	}

	// The file writes a cron expression; the same schedule given again keeps it.
	path := s.catalog.Path("report")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := strings.Replace(string(b), "schedule:\n  type: weekly\n  days: [mon, fri]\n  at: \"09:00\"\n", "schedule: 0 9 * * 1,5\n", 1)
	if content == string(b) {
		t.Fatalf("unexpected file:\n%s", b)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.catalog.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "report", Schedule: apiSchedule("mon,fri 09:00")})
	if err != nil {
		t.Fatal(err)
	}
	if got.ScheduleSource == nil || *got.ScheduleSource != "0 9 * * 1,5" {
		t.Errorf("source = %v, want the cron expression of the file", got.ScheduleSource)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "schedule: 0 9 * * 1,5\n") {
		t.Errorf("the file changed:\n%s", b)
	}

	// Another schedule is written as a type and its fields.
	got, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "report", Schedule: &genjobs.Schedule{Type: "every", Interval: ptr("2h")}})
	if err != nil {
		t.Fatal(err)
	}
	if got.ScheduleSource != nil || got.ScheduleText != "2 時間ごと" || *got.NextRunAt != at(26, 14) {
		t.Errorf("after a new schedule: %+v", got)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "schedule:\n  type: every\n  interval: 2h\n") {
		t.Errorf("file:\n%s", b)
	}

	// A schedule that does not hold together is a bad request.
	for _, sc := range []*genjobs.Schedule{
		{Type: "daily"},
		{Type: "daily", At: []string{"09:00"}, Days: []string{"mon"}},
		{Type: "every", Interval: ptr("90s")},
		{Type: "cron", Expr: ptr("0 9 * *")},
		{Type: "daily", At: []string{"09:00"}, Timezone: ptr("Mars/Olympus")},
	} {
		if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "report", Schedule: sc}); !isBadRequest(err) {
			t.Errorf("schedule %+v: err = %v, want bad_request", sc, err)
		}
	}
}

func TestUpdateVersion(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t, time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local))
	spec := onceSpec(t, "daily 09:00")
	spec.Name = "report"
	created, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if created.Version == "" {
		t.Fatal("no version")
	}
	updated, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "report", Version: &created.Version, Description: ptr("one")})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version == created.Version {
		t.Error("the version did not change")
	}
	// A change based on the old version is a conflict, and changes nothing.
	_, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "report", Version: &created.Version, Description: ptr("two")})
	var se interface{ GoaErrorName() string }
	if !errors.As(err, &se) || se.GoaErrorName() != "conflict" {
		t.Errorf("err = %v, want conflict", err)
	}
	got, _ := s.Get(ctx, &genjobs.GetPayload{Name: "report", Runs: 1})
	if *got.Job.Description != "one" || got.Job.Version != updated.Version {
		t.Errorf("job = %+v", got.Job)
	}
}

func TestPreviewSchedule(t *testing.T) {
	s, _ := newTestService(t, time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local))
	s.lang = schedule.Ja
	got, err := s.PreviewSchedule(context.Background(), &genjobs.Schedule{Type: "daily", At: []string{"18:00", "9:00"}})
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, hour int) string { return formatTime(time.Date(2026, 11, day, hour, 0, 0, 0, time.Local)) }
	if got.ScheduleText != "毎日 9:00 と 18:00" || got.Schedule.At[0] != "09:00" ||
		!slices.Equal(got.NextRuns, []string{at(26, 18), at(27, 9), at(27, 18)}) {
		t.Errorf("preview = %+v", got)
	}
	if _, err := s.PreviewSchedule(context.Background(), &genjobs.Schedule{Type: "weekly", At: []string{"09:00"}}); !isBadRequest(err) {
		t.Errorf("weekly without days: err = %v, want bad_request", err)
	}
}

func TestStatusTimezone(t *testing.T) {
	s, _ := newTestService(t, time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local))
	s.timezone = "Asia/Tokyo"
	got, err := s.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Timezone != "Asia/Tokyo" {
		t.Errorf("timezone = %q", got.Timezone)
	}
}

func TestAgentSettingsByKind(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t, time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local))
	spec := onceSpec(t, "daily 09:00") // a command job
	spec.Name = "cmd"
	j, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if j.DefaultTools != nil {
		t.Errorf("command job: default_tools = %v, want absent", *j.DefaultTools)
	}
	// Settings of claude on a command job are a bad request, not ignored.
	if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "cmd", Tools: []string{}}); !isBadRequest(err) {
		t.Errorf("tools on a command job: err = %v, want bad_request", err)
	}
	spec = onceSpec(t, "daily 09:00")
	spec.Name, spec.Model = "cmd2", ptr("sonnet")
	if _, err := s.Create(ctx, spec); !isBadRequest(err) {
		t.Errorf("model on a command job: err = %v, want bad_request", err)
	}

	spec = onceSpec(t, "daily 09:00")
	spec.Name, spec.Kind, spec.Command, spec.Prompt = "p", "prompt", nil, ptr("hi")
	p, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if p.DefaultTools == nil || !*p.DefaultTools {
		t.Errorf("prompt job: default_tools = %v, want true", p.DefaultTools)
	}
	if p, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "p", Tools: []string{}}); err != nil || *p.DefaultTools || len(p.Tools) != 0 {
		t.Errorf("tools []: %+v, %v", p, err)
	}
	if p, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "p", DefaultTools: ptr(true)}); err != nil || !*p.DefaultTools {
		t.Errorf("back to the default: %+v, %v", p, err)
	}
}

func TestListEvents(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local)
	s, st := newTestService(t, now)
	for i, kind := range []string{store.EventFailed, store.EventRecovered, store.EventFileError} {
		e := &store.Event{Kind: kind, JobName: "j", Error: "boom", At: now.Add(time.Duration(i-2) * 10 * time.Hour)}
		if err := st.AddEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	kinds := func(l *genjobs.EventList) string {
		var out []string
		for _, e := range l.Events {
			out = append(out, e.Kind)
		}
		return strings.Join(out, ",")
	}
	all, err := s.ListEvents(ctx, &genjobs.ListEventsPayload{Limit: 50})
	if err != nil || kinds(all) != "failed,recovered,file_error" || all.LastID != 3 || all.Events[0].Text == "" {
		t.Fatalf("all: %v, %+v", err, all)
	}
	since, _ := s.ListEvents(ctx, &genjobs.ListEventsPayload{Since: ptr("15h"), Limit: 50})
	if kinds(since) != "recovered,file_error" {
		t.Errorf("since 15h: %s", kinds(since))
	}
	after, _ := s.ListEvents(ctx, &genjobs.ListEventsPayload{After: ptr(int64(2)), Limit: 50})
	if kinds(after) != "file_error" || after.LastID != 3 {
		t.Errorf("after 2: %s", kinds(after))
	}
	if _, err := s.ListEvents(ctx, &genjobs.ListEventsPayload{Since: ptr("yesterday"), Limit: 50}); !isBadRequest(err) {
		t.Errorf("since yesterday: err = %v", err)
	}
}

func TestNotifyCommand(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t, time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local))
	spec := onceSpec(t, "daily 09:00")
	spec.Name, spec.NotifyCommand = "j", ptr("~/bin/page.sh")
	j, err := s.Create(ctx, spec)
	if err != nil || j.NotifyCommand == nil || *j.NotifyCommand != "~/bin/page.sh" {
		t.Fatalf("create: %+v, %v", j, err)
	}
	if g, err := s.Get(ctx, &genjobs.GetPayload{Name: "j"}); err != nil || g.Job.NotifyCommand == nil || *g.Job.NotifyCommand != "~/bin/page.sh" {
		t.Errorf("get: %+v, %v", g, err)
	}
	// It would never run with notify: false.
	if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "j", Notify: ptr(false)}); !isBadRequest(err) {
		t.Errorf("notify: false with a notify command: err = %v, want bad_request", err)
	}
	if j, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "j", NotifyCommand: ptr("")}); err != nil || j.NotifyCommand != nil {
		t.Errorf("clear: %+v, %v", j, err)
	}
}

func TestWithinJob(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local)
	s, st := newTestService(t, now)
	spec := onceSpec(t, "within 1h")
	spec.Name = "w"
	j, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if j.NextRunAt != nil || len(j.NextRuns) != 0 {
		t.Errorf("next runs %v, %v: the scheduler plans them", j.NextRunAt, j.NextRuns)
	}
	if j.Schedule.Type != "within" || *j.Schedule.Within != "1h" || j.ScheduleText == "" {
		t.Errorf("schedule %+v, %q", j.Schedule, j.ScheduleText)
	}
	// It last succeeded 2 hours ago: overdue.
	id := mustJob(t, st, "w").ID
	at := now.Add(-2 * time.Hour)
	if err := st.CreateRun(ctx, &store.Run{JobID: id, Trigger: store.TriggerSchedule, Status: store.StatusSuccess, StartedAt: at, FinishedAt: &at}); err != nil {
		t.Fatal(err)
	}
	g, err := s.Get(ctx, &genjobs.GetPayload{Name: "w"})
	if err != nil {
		t.Fatal(err)
	}
	if g.Job.State != stateOverdue || g.Job.Deadline == nil || *g.Job.Deadline != formatTime(at.Add(time.Hour)) {
		t.Errorf("state %s, deadline %v", g.Job.State, g.Job.Deadline)
	}
	list, err := s.List(ctx, &genjobs.ListPayload{})
	if err != nil || list.Counts.Overdue != 1 {
		t.Errorf("counts %+v, %v", list.Counts, err)
	}
	// Paused, it is not overdue.
	if p, err := s.Pause(ctx, &genjobs.PausePayload{Name: "w"}); err != nil || p.State != statePaused || p.Deadline != nil {
		t.Errorf("paused: %+v, %v", p, err)
	}
	if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "w", MaxWait: ptr("20m")}); !isBadRequest(err) {
		t.Errorf("max_wait on a within job: err = %v, want bad_request", err)
	}
	if p, err := s.PreviewSchedule(ctx, &genjobs.Schedule{Type: "within", Within: ptr("90m"), Anchor: ptr("start")}); err != nil ||
		*p.Schedule.Within != "1h30m" || len(p.NextRuns) != 0 {
		t.Errorf("preview: %+v, %v", p, err)
	}
}

func TestDeniedIsFailing(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local)
	s, st := newTestService(t, now)
	spec := onceSpec(t, "daily 09:00")
	spec.Name = "d"
	if _, err := s.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, &store.Run{JobID: mustJob(t, st, "d").ID, Trigger: store.TriggerSchedule, Status: store.StatusDenied,
		StartedAt: now, FinishedAt: &now}); err != nil {
		t.Fatal(err)
	}
	if g, err := s.Get(ctx, &genjobs.GetPayload{Name: "d"}); err != nil || g.Job.State != stateFailing {
		t.Errorf("state after a denied run = %v, %v; want failing", g, err)
	}
}

func mustJob(t *testing.T, st *store.Store, name string) *store.Job {
	t.Helper()
	j, err := st.GetJobByName(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestRetry(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t, time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local))
	spec := onceSpec(t, "daily 09:00")
	spec.Name, spec.Retry = "r", &genjobs.Retry{Backoff: ptr("30s")}
	j, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if j.Retry == nil || *j.Retry.MaxAttempts != 3 || *j.Retry.Backoff != "30s" || !slices.Equal(j.Retry.On, []string{"failed"}) {
		t.Errorf("retry %+v", j.Retry)
	}
	if j, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "r", Retry: &genjobs.Retry{MaxAttempts: ptr(5), On: []string{"timeout"}}}); err != nil ||
		*j.Retry.MaxAttempts != 5 || *j.Retry.Backoff != "1m" || !slices.Equal(j.Retry.On, []string{"timeout"}) {
		t.Errorf("update: %+v, %v", j, err)
	}
	if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "r", Retry: &genjobs.Retry{Backoff: ptr("soon")}}); !isBadRequest(err) {
		t.Errorf("a bad backoff: err = %v", err)
	}
	if j, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "r", NoRetry: ptr(true)}); err != nil || j.Retry != nil {
		t.Errorf("no_retry: %+v, %v", j, err)
	}
}

func TestRerun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local)
	s, st := newTestService(t, now)
	for _, name := range []string{"a", "b"} {
		spec := onceSpec(t, "daily 09:00")
		spec.Name = name
		if _, err := s.Create(ctx, spec); err != nil {
			t.Fatal(err)
		}
	}
	a := mustJob(t, st, "a")
	in := store.InputOf(a)
	in.Command = "echo then"
	past := &store.Run{JobID: a.ID, Trigger: store.TriggerSchedule, Status: store.StatusSuccess, StartedAt: now, FinishedAt: &now, Input: in}
	old := &store.Run{JobID: a.ID, Trigger: store.TriggerSchedule, Status: store.StatusSuccess, StartedAt: now, FinishedAt: &now}
	for _, r := range []*store.Run{past, old} {
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if l, err := s.Log(ctx, &genjobs.LogPayload{Name: "a", Run: &past.ID}); err != nil || l.Input == nil || *l.Input.Command != "echo then" || !l.Run.InputSaved {
		t.Errorf("log: %+v, %v", l, err)
	}
	if _, err := s.Rerun(ctx, &genjobs.RerunPayload{Name: "b", Run: past.ID}); err == nil || isBadRequest(err) {
		t.Errorf("a run of another job: err = %v, want not_found", err)
	}
	if _, err := s.Rerun(ctx, &genjobs.RerunPayload{Name: "a", Run: old.ID}); !isBadRequest(err) {
		t.Errorf("a run without input: err = %v, want bad_request", err)
	}
	r, err := s.Rerun(ctx, &genjobs.RerunPayload{Name: "a", Run: past.ID, Force: true})
	if err != nil || r.Trigger != store.TriggerRerun || r.RerunOf == nil || *r.RerunOf != past.ID || !r.InputSaved {
		t.Fatalf("rerun: %+v, %v", r, err)
	}
	for s.sched.IsRunning(a.ID) {
		time.Sleep(10 * time.Millisecond)
	}
	if l, err := s.Log(ctx, &genjobs.LogPayload{Name: "a", Run: &r.ID, Tail: 1000}); err != nil || !strings.Contains(l.Output, "then") {
		t.Errorf("the rerun ran %+v, %v", l, err)
	}
}

func TestBlackoutChecks(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t, time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local))
	if _, err := s.CreateGroup(ctx, &genjobs.CreateGroupPayload{Name: "api", MaxConcurrent: 1}); err != nil {
		t.Fatal(err)
	}
	spec := onceSpec(t, "within 1h")
	spec.Name, spec.Groups, spec.Blackout = "w", []string{"api"}, []string{"01:30-02:00"}
	j, err := s.Create(ctx, spec)
	if err != nil || !slices.Equal(j.Blackout, []string{"01:30-02:00"}) {
		t.Fatalf("create: %+v, %v", j, err)
	}
	// The window of the group makes one of 1h30m with the job's.
	if _, err := s.UpdateGroup(ctx, &genjobs.UpdateGroupPayload{Name: "api", Blackout: []string{"00:30-01:30"}}); !isBadRequest(err) || !strings.Contains(err.Error(), "job w") {
		t.Errorf("group window: err = %v, want bad_request for job w", err)
	}
	g, err := s.UpdateGroup(ctx, &genjobs.UpdateGroupPayload{Name: "api", Blackout: []string{"03:00-03:30"}, Timezone: ptr("Asia/Tokyo")})
	if err != nil || !slices.Equal(g.Blackout, []string{"03:00-03:30"}) || *g.Timezone != "Asia/Tokyo" {
		t.Errorf("group: %+v, %v", g, err)
	}
	if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "w", Blackout: []string{"01:00-02:00"}}); !isBadRequest(err) {
		t.Errorf("a window as long as within: err = %v", err)
	}
	if j, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "w", Blackout: []string{}}); err != nil || len(j.Blackout) != 0 {
		t.Errorf("clear: %+v, %v", j, err)
	}
}

func TestCheckAndItems(t *testing.T) {
	ctx := context.Background()
	s, st := newTestService(t, time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local))
	spec := onceSpec(t, "every 30m")
	spec.Name, spec.Check = "c", &genjobs.Check{Command: "./find.sh", MaxItems: ptr(5)}
	j, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if c := j.Check; c == nil || c.Command != "./find.sh" || *c.MaxItems != 5 || !*c.Dedupe || *c.Timeout != "1m" || *c.DedupeTTLDays != 30 || *c.MaxItemAttempts != 3 {
		t.Errorf("check %+v", j.Check)
	}
	if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "c", Check: &genjobs.Check{Command: " "}}); !isBadRequest(err) {
		t.Errorf("an empty command: err = %v", err)
	}
	id := mustJob(t, st, "c").ID
	if err := st.MarkItems(ctx, id, 1, []string{"a", "b"}, true, 3); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkItems(ctx, id, 2, []string{"x"}, false, 1); err != nil {
		t.Fatal(err)
	}
	if res, err := s.ListItems(ctx, &genjobs.ListItemsPayload{Name: "c", Status: ptr("dead")}); err != nil || len(res.Items) != 1 || res.Items[0].Key != "x" {
		t.Errorf("dead items: %+v, %v", res, err)
	}
	if res, err := s.ResetItems(ctx, &genjobs.ResetItemsPayload{Name: "c", Keys: []string{"a"}}); err != nil || res.Reset != 1 {
		t.Errorf("reset a: %+v, %v", res, err)
	}
	if res, _ := s.ListItems(ctx, &genjobs.ListItemsPayload{Name: "c"}); len(res.Items) != 2 {
		t.Errorf("items after a reset: %+v", res.Items)
	}
	if j, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "c", NoCheck: ptr(true)}); err != nil || j.Check != nil {
		t.Errorf("no_check: %+v, %v", j, err)
	}
}

func TestSandboxService(t *testing.T) {
	ctx := context.Background()
	s, st := newTestService(t, time.Now())
	spec := onceSpec(t, "every 30m")
	spec.Name, spec.Kind, spec.Command, spec.Prompt = "p", "prompt", nil, ptr("hi")
	spec.Sandbox = &genjobs.Sandbox{Read: []string{"~/.gitconfig"}, Network: []string{"api.github.com"}}
	j, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if sb := j.Sandbox; sb == nil || !slices.Equal(sb.Read, []string{"~/.gitconfig"}) || !slices.Equal(sb.Network, []string{"api.github.com"}) || sb.AllowBash != nil {
		t.Errorf("sandbox = %+v", j.Sandbox)
	}
	// SpecOf gives it back, for acron export and create -f.
	if sb := SpecOf(mustJob(t, st, "p"), false).Sandbox; sb == nil || !slices.Equal(sb.Read, []string{"~/.gitconfig"}) {
		t.Errorf("spec sandbox = %+v", sb)
	}
	// A run records it in its input.
	if in := store.InputOf(mustJob(t, st, "p")); in.Sandbox == nil || toInput(in).Sandbox == nil {
		t.Errorf("input = %+v", in)
	}
	if j, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "p", Sandbox: &genjobs.Sandbox{AllowBash: ptr(true)}}); err != nil || j.Sandbox == nil || len(j.Sandbox.Read) != 0 || j.Sandbox.AllowBash == nil || !*j.Sandbox.AllowBash {
		t.Errorf("replaced: %+v, %v", j.Sandbox, err)
	}
	if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "p", Sandbox: &genjobs.Sandbox{Network: []string{"http://x"}}}); !isBadRequest(err) {
		t.Errorf("a URL as a host: err = %v", err)
	}
	// A place that opens the data of acron: its job files would let a
	// command add a job without a sandbox.
	if runtime.GOOS != "windows" {
		data := t.TempDir()
		t.Setenv("ACRON_HOME", data)
		if _, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "p", Sandbox: &genjobs.Sandbox{Write: []string{filepath.Join(data, "jobs")}}}); !isBadRequest(err) || !strings.Contains(err.Error(), data) {
			t.Errorf("the data of acron as a place: err = %v", err)
		}
	}
	if j, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "p", NoSandbox: ptr(true)}); err != nil || j.Sandbox != nil {
		t.Errorf("no_sandbox: %+v, %v", j.Sandbox, err)
	}
	// Only a prompt job takes one.
	spec = onceSpec(t, "every 30m")
	spec.Name, spec.Sandbox = "c", &genjobs.Sandbox{}
	if _, err := s.Create(ctx, spec); !isBadRequest(err) {
		t.Errorf("a command job with a sandbox: err = %v", err)
	}
}

func TestDryRunService(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	ctx := context.Background()
	s, _ := newTestService(t, time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local))
	spec := onceSpec(t, "every 30m")
	spec.Name, spec.Check = "c", &genjobs.Check{Command: "printf 'a\\nb\\n'", MaxItems: ptr(1)}
	if _, err := s.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	d, err := s.DryRun(ctx, &genjobs.DryRunPayload{Name: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if !d.WouldRun || d.WaitReason != nil || d.Check == nil || len(d.Check.Items) != 2 || d.Check.Items[1].Status != "later" || *d.Stdin != "a\n" {
		t.Errorf("dry run: %+v, check %+v", d, d.Check)
	}
	if _, err := s.DryRun(ctx, &genjobs.DryRunPayload{Name: "none"}); err == nil {
		t.Error("a job that does not exist")
	}
}

func TestWarningsAndUsage(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local)
	s, st := newTestService(t, now)
	spec := onceSpec(t, "every 30m")
	spec.Name, spec.Kind, spec.Command, spec.Prompt = "p", "prompt", nil, ptr("review")
	spec.AllowedTools, spec.PermissionMode = []string{"Read", "Bash"}, ptr("acceptEdits")
	spec.Check = &genjobs.Check{Command: "./find.sh", Dedupe: ptr(false)}
	j, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Warnings) != 3 || !strings.Contains(j.Warnings[0], "unrestricted Bash") {
		t.Errorf("warnings %q", j.Warnings)
	}
	if j, _ = s.Update(ctx, &genjobs.UpdatePayload{Name: "p", AllowedTools: []string{"Bash(gh pr view:*)"}, PermissionMode: ptr(""),
		Check: &genjobs.Check{Command: "./find.sh"}}); len(j.Warnings) != 0 {
		t.Errorf("warnings after narrowing: %q", j.Warnings)
	}
	if err := st.AddUsage(ctx, mustJob(t, st, "p").ID, now.Add(-time.Hour), 2, 0.3); err != nil {
		t.Fatal(err)
	}
	g, err := s.Get(ctx, &genjobs.GetPayload{Name: "p"})
	if err != nil || g.Job.Usage == nil || g.Job.Usage.Runs24h != 2 || g.Job.Usage.CostUsd7d != 0.3 {
		t.Errorf("usage %+v, %v", g.Job.Usage, err)
	}
	list, _ := s.List(ctx, &genjobs.ListPayload{})
	if list.Jobs[0].Usage == nil || list.Jobs[0].Usage.Runs7d != 2 {
		t.Errorf("usage in the list %+v", list.Jobs[0].Usage)
	}
}

func TestHealth(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t, time.Now())
	kinds := func() []string {
		t.Helper()
		st, err := s.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var k []string
		for _, w := range st.Warnings {
			k = append(k, w.Kind)
		}
		return k
	}
	// Just started: the scheduler has not looked yet, but that is no fault.
	s.startedAt = time.Now()
	if err := s.Health(ctx); err != nil || slices.Contains(kinds(), "scheduler_stalled") {
		t.Errorf("just started: health %v, warnings %v", err, kinds())
	}
	// Started long ago, and the scheduler never looked: it is stuck.
	s.startedAt = time.Now().Add(-StallAfter - time.Second)
	if err := s.Health(ctx); err == nil || err.Error() != "scheduler_stalled" || !slices.Contains(kinds(), "scheduler_stalled") {
		t.Errorf("stuck: health %v, warnings %v", err, kinds())
	}
	// Once the scheduler runs, it looks at once.
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- s.sched.Run(runCtx) }()
	t.Cleanup(func() { stop(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for s.sched.CheckedAt().IsZero() {
		if time.Now().After(deadline) {
			t.Fatal("the scheduler did not look at the jobs")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.Health(ctx); err != nil || slices.Contains(kinds(), "scheduler_stalled") {
		t.Errorf("running: health %v, warnings %v", err, kinds())
	}
	if st, _ := s.Status(ctx); st.SchedulerCheckedAt == nil {
		t.Errorf("scheduler_checked_at is absent")
	}
}

func TestListRuns(t *testing.T) {
	ctx := context.Background()
	s, st := newTestService(t, time.Now())
	sp := onceSpec(t, "daily 09:00")
	sp.Name = "a"
	if _, err := s.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	id := mustJob(t, st, "a").ID
	// 7 runs, oldest first: success, failed, success, timeout, success, failed, success.
	statuses := []string{store.StatusSuccess, store.StatusFailed, store.StatusSuccess, store.StatusTimeout, store.StatusSuccess, store.StatusFailed, store.StatusSuccess}
	var ids []int64
	for i, status := range statuses {
		at := time.Now().Add(time.Duration(i-len(statuses)) * time.Minute)
		r := &store.Run{JobID: id, Trigger: store.TriggerSchedule, Status: status, StartedAt: at, FinishedAt: &at}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	page := func(p *genjobs.ListRunsPayload) ([]int64, int, *int64) {
		t.Helper()
		p.Name = "a"
		res, err := s.ListRuns(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, r := range res.Runs {
			got = append(got, r.ID)
		}
		return got, res.Total, res.NextBefore
	}
	// Newest first, in pages: the next page starts below the last of this one.
	got, total, next := page(&genjobs.ListRunsPayload{Limit: 3})
	if !slices.Equal(got, []int64{ids[6], ids[5], ids[4]}) || total != 7 || next == nil || *next != ids[4] {
		t.Fatalf("first page = %v, total %d, next %v", got, total, next)
	}
	got, _, next = page(&genjobs.ListRunsPayload{Limit: 3, Before: next})
	if !slices.Equal(got, []int64{ids[3], ids[2], ids[1]}) || next == nil {
		t.Fatalf("second page = %v, next %v", got, next)
	}
	got, _, next = page(&genjobs.ListRunsPayload{Limit: 3, Before: next})
	if !slices.Equal(got, []int64{ids[0]}) || next != nil {
		t.Fatalf("last page = %v, next %v", got, next)
	}
	// By status: the failures, timeouts included, and how many there are.
	got, total, next = page(&genjobs.ListRunsPayload{Limit: 10, Status: []string{store.StatusFailed, store.StatusTimeout}})
	if !slices.Equal(got, []int64{ids[5], ids[3], ids[1]}) || total != 3 || next != nil {
		t.Errorf("failures = %v, total %d, next %v", got, total, next)
	}
	if _, err := s.ListRuns(ctx, &genjobs.ListRunsPayload{Name: "nope", Limit: 3}); err == nil {
		t.Errorf("runs of a job that does not exist: no error")
	}
}

func TestMissedEventAndRun(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local)
	s, st := newTestService(t, now)
	since := now.Add(-3 * time.Hour)
	if err := st.AddEvent(ctx, &store.Event{Kind: store.EventMissed, Missed: &store.Missed{Jobs: 2, Ran: 1, Skipped: 1, Since: since, AfterStart: true}, At: now}); err != nil {
		t.Fatal(err)
	}
	l, err := s.ListEvents(ctx, &genjobs.ListEventsPayload{Limit: 50})
	if err != nil || len(l.Events) != 1 {
		t.Fatalf("events: %v, %+v", err, l)
	}
	e := l.Events[0]
	if e.Kind != "missed" || e.Job != "" || e.Missed == nil || e.Missed.Jobs != 2 || e.Missed.Ran != 1 || e.Missed.Skipped != 1 ||
		e.Missed.AfterStart == nil || !*e.Missed.AfterStart || e.Missed.Since != formatTime(since) || !strings.Contains(e.Text, "2") {
		t.Errorf("event: %+v %+v", e, e.Missed)
	}

	spec := onceSpec(t, "daily 09:00")
	spec.Name = "j"
	if _, err := s.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	sj, err := st.GetJobByName(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, &store.Run{JobID: sj.ID, Trigger: store.TriggerCatchUp, Status: store.StatusSkipped, StartedAt: now, FinishedAt: &now, Missed: 3, MissedSince: &since}); err != nil {
		t.Fatal(err)
	}
	g, err := s.Get(ctx, &genjobs.GetPayload{Name: "j", Runs: 5})
	if err != nil || len(g.Runs) == 0 {
		t.Fatalf("get: %v, %+v", err, g)
	}
	r := g.Runs[0]
	if r.Missed == nil || *r.Missed != 3 || r.MissedSince == nil || *r.MissedSince != formatTime(since) {
		t.Errorf("run: missed %v since %v", r.Missed, r.MissedSince)
	}
}

// A run past the history of its job, kept for its days, tells that its output
// and input are gone, and cannot be run again.
func TestOutputPruned(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.Local)
	s, st := newTestService(t, now)
	spec := onceSpec(t, "daily 09:00")
	spec.Name = "a"
	if _, err := s.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	a := mustJob(t, st, "a")
	var runs []*store.Run
	for i := range 3 {
		at := now.Add(time.Duration(i-3) * time.Hour)
		r := &store.Run{JobID: a.ID, Trigger: store.TriggerSchedule, Status: store.StatusSuccess, StartedAt: at, FinishedAt: &at, Input: store.InputOf(a)}
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, r)
	}
	if _, err := st.PruneRuns(ctx, a.ID, 1, now.AddDate(0, 0, -7)); err != nil {
		t.Fatal(err)
	}
	l, err := s.Log(ctx, &genjobs.LogPayload{Name: "a", Run: &runs[0].ID})
	if err != nil || l.Run.OutputPruned == nil || !*l.Run.OutputPruned || l.Run.InputSaved || l.Input != nil {
		t.Errorf("log of a pruned run: %+v, %v", l, err)
	}
	if l, err := s.Log(ctx, &genjobs.LogPayload{Name: "a", Run: &runs[2].ID}); err != nil || l.Run.OutputPruned != nil || !l.Run.InputSaved {
		t.Errorf("log of a kept run: %+v, %v", l, err)
	}
	if _, err := s.Rerun(ctx, &genjobs.RerunPayload{Name: "a", Run: runs[0].ID}); !isBadRequest(err) || !strings.Contains(err.Error(), "kept without its input") {
		t.Errorf("rerun of a pruned run: err = %v, want bad_request", err)
	}
	// The job tells its own days, and status the default of acron.
	got, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "a", HistoryDays: ptr(30)})
	if err != nil || got.HistoryDays == nil || *got.HistoryDays != 30 {
		t.Errorf("update history_days: %+v, %v", got, err)
	}
	if got, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "a", HistoryDays: ptr(0)}); err != nil || got.HistoryDays != nil {
		t.Errorf("history_days 0 for the default: %+v, %v", got, err)
	}
}

func TestOnDeniedDefaultLeftOut(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t, time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local))
	spec := onceSpec(t, "daily 09:00")
	spec.Name, spec.Kind, spec.Command, spec.Prompt, spec.OnDenied = "p", store.KindPrompt, nil, ptr("hi"), ptr("warn")
	j, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	file := func() string {
		b, err := os.ReadFile(s.catalog.Path("p"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if strings.Contains(file(), "on_denied") || j.OnDenied != nil {
		t.Errorf("created with warn: on_denied %v, file:\n%s", j.OnDenied, file())
	}
	got, err := s.Update(ctx, &genjobs.UpdatePayload{Name: "p", OnDenied: ptr("fail")})
	if err != nil || got.OnDenied == nil || *got.OnDenied != "fail" || !strings.Contains(file(), "on_denied: fail") {
		t.Errorf("update to fail: %+v, %v, file:\n%s", got, err, file())
	}
	// Set back to the default, the file is as before it was set.
	got, err = s.Update(ctx, &genjobs.UpdatePayload{Name: "p", OnDenied: ptr("warn")})
	if err != nil || got.OnDenied != nil || strings.Contains(file(), "on_denied") {
		t.Errorf("update to warn: %+v, %v, file:\n%s", got, err, file())
	}
}
