package catalog

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

var now = time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)

func newTestCatalog(t *testing.T) (*Catalog, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	jobs := filepath.Join(dir, "jobs")
	if err := os.Mkdir(jobs, 0o700); err != nil {
		t.Fatal(err)
	}
	c := New(jobs, filepath.Join(dir, "groups"), st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.now = func() time.Time { return now }
	return c, st
}

// put writes a job file as a user would, and makes its time differ from the
// one the index saw, as a later write would.
func put(t *testing.T, c *Catalog, name, content string) {
	t.Helper()
	p := c.Path(name)
	var old time.Time
	if fi, err := os.Stat(p); err == nil {
		old = fi.ModTime()
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); !fi.ModTime().After(old) {
		later := old.Add(time.Second)
		os.Chtimes(p, later, later)
	}
}

func read(t *testing.T, c *Catalog, name string) string {
	t.Helper()
	b, err := os.ReadFile(c.Path(name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustSync(t *testing.T, c *Catalog) {
	t.Helper()
	if err := c.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func job(t *testing.T, st *store.Store, name string) *store.Job {
	t.Helper()
	j, err := st.GetJobByName(context.Background(), name)
	if err != nil {
		t.Fatalf("job %s: %v", name, err)
	}
	return j
}

func fileError(t *testing.T, st *store.Store, name string) string {
	t.Helper()
	errs, err := st.FileErrors(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range errs {
		if e.Name == name {
			return e.Error
		}
	}
	return ""
}

func spec(t *testing.T, schedule string) string {
	return "# checks the weather\nkind: command\nschedule: \"" + schedule + "\"\nworkdir: " + t.TempDir() + "\ncommand: |\n  echo one\n  echo two\n"
}

func TestDecode(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		j, err := decode("a", []byte("kind: command\nschedule: '@daily'\nworkdir: /tmp\ncommand: true\n"))
		if err != nil {
			t.Fatal(err)
		}
		if j.Name != "a" || j.ID != 0 || j.TimeoutSec != 1800 || j.CatchUp != store.CatchUpOnce {
			t.Errorf("job = %+v", j)
		}
	})
	for _, tc := range []struct{ name, content, want string }{
		{"empty", "", "empty"},
		{"unknown field", "kind: command\nschedul: '@daily'\n", "schedul"},
		{"timeout format", "timeout: 30\n", "duration"},
		{"timeout seconds", "timeout: 90s\n", "whole minutes"},
		{"timeout too long", "timeout: 25h\n", "whole minutes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decode("a", []byte(tc.content))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one about %q", err, tc.want)
			}
		})
	}
}

func TestEncode(t *testing.T) {
	j := &store.Job{
		ID: 7, Name: "a", Kind: store.KindPrompt, Schedule: schedule.MustParse("0 9 * * *"), ScheduleSource: "0 9 * * *", Workdir: "/tmp", Prompt: "line 1\nline 2\n",
		AllowedTools: []string{"Read"}, TimeoutSec: 5400, CatchUp: store.CatchUpSkip,
	}
	b, err := encode(j, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"id: 7\n", "timeout: 1h30m\n", "prompt: |\n  line 1\n  line 2\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("file lacks %q:\n%s", want, b)
		}
	}
	got, err := decode("a", b)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != 7 || got.Prompt != j.Prompt || got.TimeoutSec != 5400 || got.CatchUp != store.CatchUpSkip || got.AllowedTools[0] != "Read" {
		t.Errorf("round trip = %+v", got)
	}

	t.Run("keeps comments and order", func(t *testing.T) {
		old := "# my job\nschedule: \"0 9 * * *\" # every morning\nkind: prompt\nid: 7\nworkdir: /tmp\nprompt: hi\nmodel: opus\n"
		j := &store.Job{ID: 7, Name: "a", Kind: store.KindPrompt, Schedule: schedule.MustParse("0 10 * * *"), ScheduleSource: "0 10 * * *", Workdir: "/tmp", Prompt: "hi",
			TimeoutSec: 1800, CatchUp: store.CatchUpOnce}
		b, err := encode(j, []byte(old))
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		for _, want := range []string{"# my job\n", "schedule: \"0 10 * * *\" # every morning\n"} {
			if !strings.Contains(s, want) {
				t.Errorf("file lacks %q:\n%s", want, s)
			}
		}
		if strings.Contains(s, "model") {
			t.Errorf("a field left out is still there:\n%s", s)
		}
		if strings.Index(s, "schedule") > strings.Index(s, "kind") {
			t.Errorf("the order changed:\n%s", s)
		}
		// The defaults the file leaves out are not added.
		if strings.Contains(s, "timeout") || strings.Contains(s, "catch_up") {
			t.Errorf("a default left out was added:\n%s", s)
		}
		// But a value that is not the default is.
		j.TimeoutSec, j.CatchUp = 3600, store.CatchUpSkip
		if b, err = encode(j, []byte(old)); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"timeout: 1h\n", "catch_up: skip\n"} {
			if !strings.Contains(string(b), want) {
				t.Errorf("file lacks %q:\n%s", want, b)
			}
		}
		// A default the file writes stays.
		withDefault := old + "timeout: 30m\n"
		j.TimeoutSec, j.CatchUp = 1800, store.CatchUpOnce
		if b, err = encode(j, []byte(withDefault)); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "timeout: 30m\n") {
			t.Errorf("the default the file wrote was removed:\n%s", b)
		}
	})
}

func TestFormat(t *testing.T) {
	dir := t.TempDir()
	in := "# the backup\nkind: command\nschedule: \"0 9 * * *\"   # every morning\nworkdir: " + dir + "\ncommand: true\ntimeout: 90m\nstop_grace: 1m0s\ntags: [b, a]\n"
	_, out, err := Format("backup", []byte(in), true)
	if err != nil {
		t.Fatal(err)
	}
	want := "# the backup\nkind: command\nschedule: \"0 9 * * *\" # every morning\nworkdir: " + dir + "\ncommand: \"true\"\ntimeout: 1h30m\nstop_grace: 1m\ntags: [b, a]\n"
	if string(out) != want {
		t.Errorf("Format =\n%s\nwant\n%s", out, want)
	}
	// A file in the form is left as it is.
	if _, again, err := Format("backup", out, true); err != nil || string(again) != string(out) {
		t.Errorf("Format of a formatted file =\n%s, %v", again, err)
	}
	for name, bad := range map[string]string{
		"backup":   "kind: command\nschedule: daily 25:00\nworkdir: " + dir + "\ncommand: x\n",
		"Bad Name": "kind: command\nschedule: daily 09:00\nworkdir: " + dir + "\ncommand: x\n",
		"nowork":   "kind: command\nschedule: daily 09:00\nworkdir: relative\ncommand: x\n",
		"unknown":  "kind: command\nschedule: daily 09:00\nworkdir: " + dir + "\ncommand: x\ncolor: red\n",
	} {
		if _, out, err := Format(name, []byte(bad), true); err == nil {
			t.Errorf("Format(%s) = %s, want an error", name, out)
		}
	}

	// The workdir need not be on this machine when it is not checked; it is
	// still an absolute path.
	elsewhere := "kind: command\nschedule: daily 09:00\nworkdir: " + filepath.Join(dir, "gone") + "\ncommand: x\n"
	if _, _, err := Format("elsewhere", []byte(elsewhere), true); err == nil {
		t.Errorf("Format of a workdir not here: no error")
	}
	if _, out, err := Format("elsewhere", []byte(elsewhere), false); err != nil || string(out) != elsewhere {
		t.Errorf("Format without the workdir checked = %s, %v", out, err)
	}
	if _, _, err := Format("relative", []byte("kind: command\nschedule: daily 09:00\nworkdir: rel\ncommand: x\n"), false); err == nil {
		t.Errorf("Format of a relative workdir without the workdir checked: no error")
	}

	_, g, err := FormatGroup("api", []byte("max_concurrent: 2 # the server takes 2\nmin_gap: 60s\nqueue: strict\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "max_concurrent: 2 # the server takes 2\nmin_gap: 1m\n"; string(g) != want {
		t.Errorf("FormatGroup =\n%s\nwant\n%s", g, want)
	}
	if _, _, err := FormatGroup("api", []byte("max_concurrent: 0\n")); err == nil {
		t.Errorf("FormatGroup of a group without slots: no error")
	}
}

func TestScheduleInFile(t *testing.T) {
	head := "kind: command\nworkdir: /tmp\ncommand: true\n"
	t.Run("mapping", func(t *testing.T) {
		j, err := decode("a", []byte(head+"schedule:\n  type: weekly\n  days: [thu, Monday]\n  at: 9:00\n"))
		if err != nil {
			t.Fatal(err)
		}
		want := schedule.Spec{Type: schedule.Weekly, Days: []string{"mon", "thu"}, At: []string{"09:00"}}
		if !j.Schedule.Equal(want) || j.ScheduleSource != "" {
			t.Errorf("schedule = %+v, source %q", j.Schedule, j.ScheduleSource)
		}
	})
	t.Run("string", func(t *testing.T) {
		j, err := decode("a", []byte(head+"schedule: 0 9 * * 1-5\n"))
		if err != nil {
			t.Fatal(err)
		}
		if j.Schedule.Type != schedule.Weekdays || j.ScheduleSource != "0 9 * * 1-5" {
			t.Errorf("schedule = %+v, source %q", j.Schedule, j.ScheduleSource)
		}
	})
	for _, tc := range []struct{ name, schedule, want string }{
		{"missing", "", "needs a schedule"},
		{"unknown field", "\n  type: daily\n  at: 09:00\n  hour: 9", "hour"},
		{"field of another type", "\n  type: daily\n  at: 09:00\n  days: mon", "days"},
		{"bad string", " every morning", "every morning"},
		{"list", " [daily]", "a mapping with a type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := head
			if tc.schedule != "" {
				content += "schedule:" + tc.schedule + "\n"
			}
			_, err := decode("a", []byte(content))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one about %q", err, tc.want)
			}
		})
	}

	j := &store.Job{ID: 7, Name: "a", Kind: store.KindCommand, Command: "true", Workdir: "/tmp", TimeoutSec: 1800,
		CatchUp: store.CatchUpOnce}
	t.Run("a string stays", func(t *testing.T) {
		old := head + "schedule: 0 9 * * 1-5 # weekday mornings\n"
		j.Schedule, j.ScheduleSource = schedule.MustParse("0 9 * * 1-5"), "0 9 * * 1-5"
		b, err := encode(j, []byte(old))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "schedule: 0 9 * * 1-5 # weekday mornings\n") {
			t.Errorf("the schedule changed:\n%s", b)
		}
	})
	t.Run("a mapping written another way stays", func(t *testing.T) {
		old := head + "schedule: # mornings\n  type: weekly\n  days: [thu, mon]\n  at: 9:00\n"
		j.Schedule, j.ScheduleSource = schedule.MustParse("mon,thu 09:00"), ""
		b, err := encode(j, []byte(old))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "days: [thu, mon]\n") || !strings.Contains(string(b), "at: 9:00\n") {
			t.Errorf("the schedule was rewritten:\n%s", b)
		}
	})
	t.Run("a new schedule is a mapping", func(t *testing.T) {
		old := head + "schedule: 0 9 * * 1-5 # mornings\ncatch_up: once\n"
		j.Schedule, j.ScheduleSource = schedule.MustParse("daily 09:00,18:00"), ""
		b, err := encode(j, []byte(old))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "schedule: # mornings\n  type: daily\n  at: [\"09:00\", \"18:00\"]\ncatch_up: once\n") {
			t.Errorf("schedule not written as a mapping:\n%s", b)
		}
		got, err := decode("a", b)
		if err != nil || !got.Schedule.Equal(j.Schedule) {
			t.Errorf("round trip = %+v, %v", got, err)
		}
	})
}

// A schedule written another way, with the same meaning, keeps the next run.
func TestSyncSameScheduleAnotherWay(t *testing.T) {
	c, st := newTestCatalog(t)
	put(t, c, "weather", spec(t, "0 13 * * *"))
	mustSync(t, c)
	j := job(t, st, "weather")
	moved := now.Add(5 * time.Minute)
	if err := st.SetJobState(context.Background(), j.ID, true, &moved); err != nil {
		t.Fatal(err)
	}
	put(t, c, "weather", strings.Replace(read(t, c, "weather"), `"0 13 * * *"`, "{type: daily, at: \"13:00\"}", 1))
	mustSync(t, c)
	got := job(t, st, "weather")
	if got.ScheduleSource != "" || got.Schedule.Type != schedule.Daily {
		t.Errorf("schedule = %+v, source %q", got.Schedule, got.ScheduleSource)
	}
	if got.NextRunAt == nil || !got.NextRunAt.Equal(moved) {
		t.Errorf("next run = %v, want it kept at %v", got.NextRunAt, moved)
	}
}

func TestSyncNewFile(t *testing.T) {
	c, st := newTestCatalog(t)
	put(t, c, "weather", spec(t, "0 13 * * *"))
	mustSync(t, c)

	j := job(t, st, "weather")
	if j.ID == 0 || !j.Enabled || j.NextRunAt == nil || !j.NextRunAt.Equal(now.Add(time.Hour)) {
		t.Errorf("job = %+v", j)
	}
	if j.Command != "echo one\necho two\n" {
		t.Errorf("command = %q", j.Command)
	}
	// The ID is written in the file, and the comment stays.
	s := read(t, c, "weather")
	if !strings.HasPrefix(s, "# checks the weather\nid: ") {
		t.Errorf("file:\n%s", s)
	}

	// Read again, nothing changes: the write of the ID is known.
	changed := false
	c.OnChange(func() { changed = true })
	mustSync(t, c)
	if changed {
		t.Error("a sync without changes reported a change")
	}
}

func TestSyncChange(t *testing.T) {
	c, st := newTestCatalog(t)
	ctx := context.Background()
	put(t, c, "weather", spec(t, "0 13 * * *"))
	mustSync(t, c)
	j := job(t, st, "weather")

	// A change of the description keeps the next run, even when it is due.
	due := now.Add(-time.Minute)
	if err := st.SetNextRun(ctx, j.ID, &due); err != nil {
		t.Fatal(err)
	}
	put(t, c, "weather", strings.Replace(read(t, c, "weather"), "kind:", "description: sunny\nkind:", 1))
	mustSync(t, c)
	got := job(t, st, "weather")
	if got.Description != "sunny" || !got.NextRunAt.Equal(due) {
		t.Errorf("after a new description: %+v", got)
	}

	// A change of the schedule computes the next run from now.
	put(t, c, "weather", strings.Replace(read(t, c, "weather"), "0 13 * * *", "0 15 * * *", 1))
	mustSync(t, c)
	got = job(t, st, "weather")
	if got.ID != j.ID || !got.NextRunAt.Equal(now.Add(3*time.Hour)) {
		t.Errorf("after a new schedule: %+v", got)
	}

	// A paused job stays paused.
	if err := st.SetJobState(ctx, j.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	put(t, c, "weather", strings.Replace(read(t, c, "weather"), "0 15 * * *", "0 16 * * *", 1))
	mustSync(t, c)
	if got := job(t, st, "weather"); got.Enabled || got.NextRunAt != nil || got.ScheduleSource != "0 16 * * *" {
		t.Errorf("paused job after a new schedule: %+v", got)
	}
}

func TestSyncInvalid(t *testing.T) {
	c, st := newTestCatalog(t)
	put(t, c, "weather", spec(t, "0 13 * * *"))
	mustSync(t, c)
	good := read(t, c, "weather")

	// A broken file: the job keeps its last good definition.
	put(t, c, "weather", strings.Replace(good, "0 13 * * *", "every morning", 1))
	mustSync(t, c)
	if got := job(t, st, "weather"); got.ScheduleSource != "0 13 * * *" {
		t.Errorf("schedule = %q, want the last good one", got.ScheduleSource)
	}
	if e := fileError(t, st, "weather"); !strings.Contains(e, "every morning") {
		t.Errorf("file error = %q", e)
	}

	// Fixed: the error goes away.
	put(t, c, "weather", strings.Replace(good, "0 13 * * *", "0 14 * * *", 1))
	mustSync(t, c)
	if got := job(t, st, "weather"); got.ScheduleSource != "0 14 * * *" {
		t.Errorf("schedule = %q after the fix", got.ScheduleSource)
	}
	if e := fileError(t, st, "weather"); e != "" {
		t.Errorf("file error = %q after the fix", e)
	}

	// A new file that is broken, and one with a bad name: errors, no jobs.
	put(t, c, "broken", "kind: [\n")
	put(t, c, "Bad Name", spec(t, "@daily"))
	put(t, c, "past", spec(t, "@once 2026-11-26T11:00"))
	mustSync(t, c)
	for _, name := range []string{"broken", "Bad Name", "past"} {
		if e := fileError(t, st, name); e == "" {
			t.Errorf("%s: no file error", name)
		}
		if _, err := st.GetJobByName(context.Background(), name); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: indexed", name)
		}
	}

	// Removed, the errors of the files go too.
	os.Remove(c.Path("broken"))
	mustSync(t, c)
	if e := fileError(t, st, "broken"); e != "" {
		t.Errorf("error of a removed file = %q", e)
	}
}

func TestSyncRemoveAndRestore(t *testing.T) {
	c, st := newTestCatalog(t)
	ctx := context.Background()
	put(t, c, "weather", spec(t, "0 13 * * *"))
	mustSync(t, c)
	j := job(t, st, "weather")
	if err := st.CreateRun(ctx, &store.Run{JobID: j.ID, Trigger: store.TriggerManual, Status: store.StatusSuccess, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	content := read(t, c, "weather")

	os.Remove(c.Path("weather"))
	mustSync(t, c)
	if _, err := st.GetJobByName(ctx, "weather"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a removed file is still indexed: %v", err)
	}

	// Back, with its ID: the job has its runs again.
	put(t, c, "weather", content)
	mustSync(t, c)
	got := job(t, st, "weather")
	if got.ID != j.ID || !got.Enabled || got.NextRunAt == nil {
		t.Errorf("restored job = %+v", got)
	}
	if runs, _ := st.ListRuns(ctx, j.ID, 10); len(runs) != 1 {
		t.Errorf("runs of the restored job = %d, want 1", len(runs))
	}
}

func TestSyncRenameAndCopy(t *testing.T) {
	c, st := newTestCatalog(t)
	ctx := context.Background()
	put(t, c, "weather", spec(t, "0 13 * * *"))
	mustSync(t, c)
	j := job(t, st, "weather")

	// Renamed: the same job under the new name.
	if err := os.Rename(c.Path("weather"), c.Path("forecast")); err != nil {
		t.Fatal(err)
	}
	mustSync(t, c)
	if got := job(t, st, "forecast"); got.ID != j.ID {
		t.Errorf("renamed job ID = %d, want %d", got.ID, j.ID)
	}
	if _, err := st.GetJobByName(ctx, "weather"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the old name is still indexed: %v", err)
	}

	// Copied: the copy is another job, with an ID of its own.
	put(t, c, "forecast-2", read(t, c, "forecast"))
	mustSync(t, c)
	orig, cp := job(t, st, "forecast"), job(t, st, "forecast-2")
	if orig.ID != j.ID || cp.ID == j.ID {
		t.Errorf("IDs: original %d, copy %d; want %d and another", orig.ID, cp.ID, j.ID)
	}
	if !strings.Contains(read(t, c, "forecast-2"), "id: "+strconv.FormatInt(cp.ID, 10)+"\n") {
		t.Errorf("the copy's file does not have its new ID:\n%s", read(t, c, "forecast-2"))
	}
}

func TestWrites(t *testing.T) {
	c, st := newTestCatalog(t)
	ctx := context.Background()
	next := now.Add(time.Hour)
	j := &store.Job{Name: "weather", Kind: store.KindCommand, Schedule: schedule.MustParse("0 13 * * *"), Command: "true",
		Workdir: t.TempDir(), TimeoutSec: 1800, CatchUp: store.CatchUpOnce, Enabled: true, NextRunAt: &next}
	if err := c.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	if j.ID == 0 || !j.Enabled || !j.NextRunAt.Equal(next) {
		t.Errorf("created = %+v", j)
	}
	if err := c.Create(ctx, &store.Job{Name: "weather"}); !errors.Is(err, ErrExists) {
		t.Errorf("create again: err = %v, want ErrExists", err)
	}

	// The user adds a comment; an update from the API keeps it.
	put(t, c, "weather", "# mine\n"+read(t, c, "weather"))
	mustSync(t, c)
	j = job(t, st, "weather")
	j.Command = "echo hi"
	if err := c.Update(ctx, j, ""); err != nil {
		t.Fatal(err)
	}
	s := read(t, c, "weather")
	if d, err := decode("weather", []byte(s)); err != nil || !strings.HasPrefix(s, "# mine\n") || d.Command != "echo hi" {
		t.Errorf("file after update (%v):\n%s", err, s)
	}

	// The file changed on disk and was not read yet: the update is refused,
	// and the file is read.
	put(t, c, "weather", strings.Replace(read(t, c, "weather"), "echo hi", "echo disk", 1))
	j.Command = "echo api"
	if err := c.Update(ctx, j, ""); !errors.Is(err, ErrChanged) {
		t.Errorf("update over a change on disk: err = %v, want ErrChanged", err)
	}
	if got := job(t, st, "weather"); got.Command != "echo disk" {
		t.Errorf("command = %q, want the one on disk", got.Command)
	}

	if err := c.Delete(ctx, j); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.Path("weather")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file after delete: %v", err)
	}
	if state, _ := st.GetJobState(ctx, j.ID); state.Exists {
		t.Error("state after delete")
	}
}

func TestWatch(t *testing.T) {
	c, st := newTestCatalog(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changed := make(chan struct{}, 10)
	c.OnChange(func() { changed <- struct{}{} })
	go c.Watch(ctx)
	time.Sleep(100 * time.Millisecond) // let it start watching

	put(t, c, "weather", spec(t, "0 13 * * *"))
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("a new file was not read")
	}
	job(t, st, "weather")
}

func TestStopSettings(t *testing.T) {
	j, err := decode("j", []byte("kind: command\nschedule: daily 09:00\nworkdir: /tmp\ncommand: \"true\"\ninterruptible: true\nstop_grace: 30s\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !j.Interruptible || j.StopGrace != 30*time.Second || j.Grace() != 30*time.Second {
		t.Errorf("job = interruptible %v, stop_grace %s", j.Interruptible, j.StopGrace)
	}
	b, err := encode(j, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, "interruptible: true\n") || !strings.Contains(s, "stop_grace: 30s\n") {
		t.Errorf("file:\n%s", b)
	}

	// The defaults are left out of the file.
	j.Interruptible, j.StopGrace = false, store.DefaultStopGrace
	b, _ = encode(j, nil)
	if s := string(b); strings.Contains(s, "interruptible") || strings.Contains(s, "stop_grace") {
		t.Errorf("defaults written:\n%s", b)
	}

	for _, d := range []time.Duration{500 * time.Millisecond, 2 * time.Minute, 1500 * time.Millisecond} {
		j.StopGrace = d
		if err := Validate(j); err == nil || !strings.Contains(err.Error(), "stop_grace") {
			t.Errorf("stop_grace %s: err = %v", d, err)
		}
	}
}

func TestHistorySetting(t *testing.T) {
	j, err := decode("j", []byte("kind: command\nschedule: daily 09:00\nworkdir: /tmp\ncommand: \"true\"\nhistory: 500\n"))
	if err != nil {
		t.Fatal(err)
	}
	if j.History != 500 {
		t.Errorf("history = %d", j.History)
	}
	if b, _ := encode(j, nil); !strings.Contains(string(b), "history: 500\n") {
		t.Errorf("file:\n%s", b)
	}
	j.History = MaxHistory + 1
	if err := Validate(j); err == nil || !strings.Contains(err.Error(), "history") {
		t.Errorf("err = %v", err)
	}

	j, err = decode("j", []byte("kind: command\nschedule: daily 09:00\nworkdir: /tmp\ncommand: \"true\"\nhistory_days: 30\n"))
	if err != nil || j.HistoryDays != 30 {
		t.Fatalf("history_days = %v, %v", j, err)
	}
	if b, _ := encode(j, nil); !strings.Contains(string(b), "history_days: 30\n") {
		t.Errorf("file:\n%s", b)
	}
	for _, d := range []int{-1, MaxHistoryDays + 1} {
		j.HistoryDays = d
		if err := Validate(j); err == nil || !strings.Contains(err.Error(), "history_days") {
			t.Errorf("history_days %d: err = %v", d, err)
		}
	}
}

func TestToolSettings(t *testing.T) {
	base := "kind: prompt\nschedule: daily 09:00\nworkdir: /tmp\nprompt: hi\n"
	for _, c := range []struct {
		file  string
		tools []string // nil: left out
	}{
		{"", nil},
		{"tools: []\n", []string{}},
		{"tools: [Read, Grep]\n", []string{"Read", "Grep"}},
	} {
		j, err := decode("j", []byte(base+c.file+"disallowed_tools: [Bash]\n"))
		if err != nil {
			t.Fatal(err)
		}
		if (j.Tools == nil) != (c.tools == nil) || strings.Join(j.Tools, ",") != strings.Join(c.tools, ",") {
			t.Errorf("%q: tools = %#v, want %#v", c.file, j.Tools, c.tools)
		}
		if strings.Join(j.DisallowedTools, ",") != "Bash" {
			t.Errorf("disallowed = %v", j.DisallowedTools)
		}
		b, err := encode(j, nil)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if written := strings.Contains("\n"+s, "\ntools:"); written != (c.tools != nil) {
			t.Errorf("tools written = %v, want %v:\n%s", written, c.tools != nil, s)
		}
		if again, err := decode("j", b); err != nil || (again.Tools == nil) != (c.tools == nil) {
			t.Errorf("round trip: %#v, %v", again.Tools, err)
		}
	}
}

// A command job does not take the settings of claude: they would be ignored.
func TestCommandJobRejectsAgentSettings(t *testing.T) {
	base := "kind: command\nschedule: daily 09:00\nworkdir: " + t.TempDir() + "\ncommand: \"true\"\n"
	j, err := decode("j", []byte(base))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(j); err != nil {
		t.Fatalf("plain command job: %v", err)
	}
	for _, extra := range []string{"allowed_tools: [Read]\n", "disallowed_tools: [Bash]\n", "tools: []\n", "model: sonnet\n", "permission_mode: plan\n", "prompt: hi\n", "sandbox: {}\n"} {
		j, err := decode("j", []byte(base+extra))
		if err != nil {
			t.Fatal(err)
		}
		name := strings.SplitN(extra, ":", 2)[0]
		if err := Validate(j); err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "kind prompt") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// The settings a prompt job gives to claude cannot begin with - and be
// taken for another flag.
func TestPromptJobAgentValues(t *testing.T) {
	base := "kind: prompt\nschedule: daily 09:00\nworkdir: " + t.TempDir() + "\nprompt: hi\n"
	for extra, ok := range map[string]bool{
		"":                                 true,
		"model: sonnet\n":                  true,
		"model: claude-sonnet-5-5\n":       true,
		"model: \"sonnet[1m]\"\n":          true,
		"model: us.anthropic.claude-x:0\n": true,
		"permission_mode: acceptEdits\n":   true,
		"allowed_tools: [Read, \"Bash(git log --oneline:*)\"]\n": true,
		"model: --dangerously-skip-permissions\n":                false,
		"model: \"a b\"\n":                                             false,
		"permission_mode: \"-x\"\n":                                    false,
		"permission_mode: \"plan --y\"\n":                              false,
		"allowed_tools: [\"--dangerously-skip-permissions\"]\n":        false,
		"disallowed_tools: [\"\"]\n":                                   false,
		"tools: [\"-x\"]\n":                                            false,
		"allowed_tools: [\"Bash(echo a,b)\"]\n":                        false,
		"sandbox: {}\n":                                                true,
		"sandbox: {read: [~/.gitconfig], network: [api.github.com]}\n": true,
		"sandbox: {network: [\"https://x\"]}\n":                        false,
		"sandbox: {read: [\"~other\"]}\n":                              false,
	} {
		j, err := decode("j", []byte(base+extra))
		if err != nil {
			t.Fatal(err)
		}
		if err := Validate(j); (err == nil) != ok {
			t.Errorf("%q: err = %v", extra, err)
		}
	}
}

func TestNotifySetting(t *testing.T) {
	base := "kind: command\nschedule: daily 09:00\nworkdir: /tmp\ncommand: \"true\"\n"
	for extra, quiet := range map[string]bool{"": false, "notify: true\n": false, "notify: false\n": true} {
		j, err := decode("j", []byte(base+extra))
		if err != nil {
			t.Fatal(err)
		}
		if j.Quiet != quiet {
			t.Errorf("%q: quiet = %v", extra, j.Quiet)
		}
		b, _ := encode(j, nil)
		if written := strings.Contains(string(b), "notify: false"); written != quiet {
			t.Errorf("%q: file:\n%s", extra, b)
		}
	}
}

func TestNotifyCommand(t *testing.T) {
	base := "kind: command\nschedule: daily 09:00\nworkdir: " + t.TempDir() + "\ncommand: \"true\"\n"
	j, err := decode("j", []byte(base+"notify_command: ~/bin/page.sh\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(j); err != nil || j.NotifyCommand != "~/bin/page.sh" {
		t.Errorf("notify_command = %q, %v", j.NotifyCommand, err)
	}
	if b, _ := encode(j, nil); !strings.Contains(string(b), "notify_command: ~/bin/page.sh") {
		t.Errorf("file:\n%s", b)
	}
	j.NotifyCommand = ""
	if b, _ := encode(j, nil); strings.Contains(string(b), "notify_command") {
		t.Errorf("an empty notify_command is written:\n%s", b)
	}
	// It would never run.
	j, err = decode("j", []byte(base+"notify: false\nnotify_command: ~/bin/page.sh\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(j); err == nil || !strings.Contains(err.Error(), "notify_command") {
		t.Errorf("notify: false with notify_command: err = %v", err)
	}
}

func TestNotifyOn(t *testing.T) {
	base := "kind: command\nschedule: daily 09:00\nworkdir: " + t.TempDir() + "\ncommand: \"true\"\n"
	j, err := decode("j", []byte(base+"notify_on: [finished, started, finished]\n"))
	if err != nil {
		t.Fatal(err)
	}
	// In the order of store.NotifyOn, once each.
	if err := Validate(j); err != nil || !slices.Equal(j.NotifyOn, []string{"started", "finished"}) {
		t.Errorf("notify_on = %v, %v", j.NotifyOn, err)
	}
	if b, _ := encode(j, nil); !strings.Contains(string(b), "notify_on: [started, finished]\n") {
		t.Errorf("file:\n%s", b)
	}
	j.NotifyOn = nil
	if b, _ := encode(j, nil); strings.Contains(string(b), "notify_on") {
		t.Errorf("no notify_on is written:\n%s", b)
	}
	for extra, want := range map[string]string{
		"notify_on: [begun]\n":                  `notify_on "begun"`,
		"notify: false\nnotify_on: [started]\n": "notify: false",
	} {
		j, err := decode("j", []byte(base+extra))
		if err != nil {
			t.Fatal(err)
		}
		if err := Validate(j); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", extra, err)
		}
	}
}

func TestOnDenied(t *testing.T) {
	dir := t.TempDir()
	prompt := "kind: prompt\nschedule: daily 09:00\nworkdir: " + dir + "\nprompt: hi\n"
	for _, v := range []string{"", "warn", "fail"} {
		src := prompt
		if v != "" {
			src += "on_denied: " + v + "\n"
		}
		j, err := decode("j", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if err := Validate(j); err != nil || j.OnDenied != v {
			t.Errorf("on_denied %q: %q, %v", v, j.OnDenied, err)
		}
		// Written back as it was given: left out by default.
		b, _ := encode(j, nil)
		if got := strings.Contains(string(b), "on_denied: "+v+"\n"); got != (v != "") || (v == "" && strings.Contains(string(b), "on_denied")) {
			t.Errorf("on_denied %q, file:\n%s", v, b)
		}
	}
	command := "kind: command\nschedule: daily 09:00\nworkdir: " + dir + "\ncommand: \"true\"\n"
	for src, want := range map[string]string{
		prompt + "on_denied: ignore\n": `on_denied "ignore"`,
		command + "on_denied: fail\n":  "on_denied: only a job of kind prompt",
	} {
		j, err := decode("j", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if err := Validate(j); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", src, err)
		}
	}
}

func TestWithinFile(t *testing.T) {
	base := "kind: command\nworkdir: " + t.TempDir() + "\ncommand: \"true\"\n"
	j, err := decode("j", []byte(base+"schedule:\n  type: within\n  within: 60m\n  min_interval: 40m\n  anchor: start\n  retry_after: 10m\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := schedule.Spec{Type: schedule.Within, Within: "1h", MinInterval: "40m", Anchor: schedule.AnchorStart, RetryAfter: "10m"}
	if err := Validate(j); err != nil || !j.Schedule.Equal(want) {
		t.Fatalf("schedule %+v, %v", j.Schedule, err)
	}
	b, _ := encode(j, nil)
	again, err := decode("j", b)
	if err != nil || !again.Schedule.Equal(want) {
		t.Errorf("round trip: %+v, %v\n%s", again.Schedule, err, b)
	}
	if j, err = decode("j", []byte(base+"schedule: within 1h\n")); err != nil || j.Schedule.Within != "1h" {
		t.Errorf("within 1h: %+v, %v", j.Schedule, err)
	}
	j, err = decode("j", []byte(base+"schedule: within 1h\nmax_wait: 20m\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(j); err == nil || !strings.Contains(err.Error(), "max_wait") {
		t.Errorf("max_wait with within: err = %v", err)
	}
}

func TestRetryFile(t *testing.T) {
	base := "kind: command\nschedule: daily 09:00\nworkdir: " + t.TempDir() + "\ncommand: \"true\"\n"
	j, err := decode("j", []byte(base+"retry: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(j); err != nil {
		t.Fatal(err)
	}
	want := store.Retry{MaxAttempts: 3, Backoff: time.Minute, On: []string{store.StatusFailed}}
	if j.Retry == nil || j.Retry.MaxAttempts != want.MaxAttempts || j.Retry.Backoff != want.Backoff || !slices.Equal(j.Retry.On, want.On) {
		t.Errorf("defaults: %+v", j.Retry)
	}
	if b, _ := encode(j, nil); !strings.Contains(string(b), "retry: {}") {
		t.Errorf("the defaults are written:\n%s", b)
	}
	j, err = decode("j", []byte(base+"retry:\n  max_attempts: 5\n  backoff: 30s\n  on: [aborted, failed]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(j); err != nil || j.Retry.MaxAttempts != 5 || j.Retry.Backoff != 30*time.Second ||
		!slices.Equal(j.Retry.On, []string{store.StatusFailed, store.StatusAborted}) {
		t.Errorf("retry %+v, %v", j.Retry, err)
	}
	b, _ := encode(j, nil)
	if again, err := decode("j", b); err != nil || Validate(again) != nil || again.Retry.MaxAttempts != 5 || again.Retry.Backoff != 30*time.Second {
		t.Errorf("round trip: %+v, %v\n%s", again.Retry, err, b)
	}
	for extra, msg := range map[string]string{
		"retry:\n  max_attempts: 1\n":  "max_attempts",
		"retry:\n  max_attempts: 11\n": "max_attempts",
		"retry:\n  backoff: 1s\n":      "backoff",
		"retry:\n  backoff: 1h\n":      "backoff",
		"retry:\n  on: [denied]\n":     "allow the tool",
	} {
		j, err := decode("j", []byte(base+extra))
		if err == nil {
			err = Validate(j)
		}
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: err = %v, want %q", extra, err, msg)
		}
	}
	within := strings.Replace(base, "daily 09:00", "within 1h", 1)
	if j, err := decode("j", []byte(within+"retry: {}\n")); err != nil || Validate(j) == nil {
		t.Errorf("retry on a within job: %v", err)
	}
}

func TestBlackoutFile(t *testing.T) {
	base := "kind: command\nschedule: daily 09:00\nworkdir: " + t.TempDir() + "\ncommand: \"true\"\n"
	j, err := decode("j", []byte(base+"blackout: [\" Mon-Fri 12:00-13:00\", 23:00-01:00]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(j); err != nil || !slices.Equal(j.Blackout, []string{"mon-fri 12:00-13:00", "23:00-01:00"}) {
		t.Errorf("blackout %q, %v", j.Blackout, err)
	}
	b, _ := encode(j, nil)
	if again, err := decode("j", b); err != nil || !slices.Equal(again.Blackout, j.Blackout) {
		t.Errorf("round trip: %q, %v\n%s", again.Blackout, err, b)
	}
	if j, err := decode("j", []byte(base+"blackout: [noon]\n")); err != nil || Validate(j) == nil {
		t.Errorf("a bad window: %v", err)
	}

	g, err := decodeGroup("api", []byte("max_concurrent: 1\nblackout: [02:00-04:00]\ntimezone: Asia/Tokyo\n"))
	if err != nil || !slices.Equal(g.Blackout, []string{"02:00-04:00"}) || g.Timezone != "Asia/Tokyo" {
		t.Errorf("group: %+v, %v", g, err)
	}
	for body, msg := range map[string]string{
		"max_concurrent: 1\nblackout: [00:00-24:00]\n":                 "all the time",
		"max_concurrent: 1\nblackout: [02:00-04:00]\ntimezone: Mars\n": "timezone",
	} {
		if _, err := decodeGroup("api", []byte(body)); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: err = %v, want %q", body, err, msg)
		}
	}

	// A within job and the windows of its group together.
	within := strings.Replace(base, "daily 09:00", "within 1h", 1)
	j, _ = decode("j", []byte(within+"groups: [api]\nblackout: [01:30-02:00]\n"))
	if err := Validate(j); err != nil {
		t.Fatal(err)
	}
	g.Timezone = ""
	if err := CheckBlackouts(j, map[string]*store.Group{"api": g}, time.Now()); err == nil || !strings.Contains(err.Error(), "within") {
		t.Errorf("1h30m of windows on within 1h: err = %v", err)
	}
	if err := CheckBlackouts(j, nil, time.Now()); err != nil {
		t.Errorf("its own window only: %v", err)
	}
}

func TestCheckFile(t *testing.T) {
	base := "kind: command\nschedule: every 30m\nworkdir: " + t.TempDir() + "\ncommand: \"true\"\n"
	j, err := decode("j", []byte(base+"check:\n  command: ./find.sh\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(j); err != nil {
		t.Fatal(err)
	}
	c := j.Check
	if c.Command != "./find.sh" || c.Timeout != time.Minute || !c.Dedupe || c.DedupeTTL != 30*24*time.Hour || c.MaxItems != 10 || c.MaxItemAttempts != 3 {
		t.Errorf("defaults: %+v", c)
	}
	if b, _ := encode(j, nil); !strings.Contains(string(b), "check:\n  command: ./find.sh\n") || strings.Contains(string(b), "max_items") {
		t.Errorf("file:\n%s", b)
	}
	j, err = decode("j", []byte(base+"check:\n  command: ./find.sh\n  timeout: 30s\n  dedupe: false\n  dedupe_ttl_days: 7\n  max_items: 3\n  max_item_attempts: 1\n"))
	if err != nil || Validate(j) != nil {
		t.Fatalf("%v", err)
	}
	b, _ := encode(j, nil)
	again, err := decode("j", b)
	if err != nil || Validate(again) != nil || *again.Check != *j.Check {
		t.Errorf("round trip: %+v, %v\n%s", again.Check, err, b)
	}
	for extra, msg := range map[string]string{
		"check:\n  timeout: 30s\n":                        "check.command",
		"check:\n  command: x\n  timeout: 2h\n":           "check.timeout",
		"check:\n  command: x\n  max_items: 101\n":        "max_items",
		"check:\n  command: x\n  dedupe_ttl_days: 0\n":    "",
		"check:\n  command: x\n  max_item_attempts: 11\n": "max_item_attempts",
	} {
		j, err := decode("j", []byte(base+extra))
		if err == nil {
			err = Validate(j)
		}
		if msg == "" && err != nil || msg != "" && (err == nil || !strings.Contains(err.Error(), msg)) {
			t.Errorf("%q: err = %v, want %q", extra, err, msg)
		}
	}
}

func TestCheckMode(t *testing.T) {
	base := "kind: command\nschedule: every 30m\nworkdir: " + t.TempDir() + "\ncommand: \"true\"\n"
	j, err := decode("j", []byte(base+"check:\n  command: x\n  mode: per_item\n"))
	if err != nil || Validate(j) != nil || !j.Check.PerItem() {
		t.Fatalf("per_item: %+v, %v", j.Check, err)
	}
	if b, _ := encode(j, nil); !strings.Contains(string(b), "mode: per_item") {
		t.Errorf("file:\n%s", b)
	}
	j, _ = decode("j", []byte(base+"check:\n  command: x\n"))
	if Validate(j); j.Check.Mode != store.CheckBatch {
		t.Errorf("default mode %q", j.Check.Mode)
	}
	if b, _ := encode(j, nil); strings.Contains(string(b), "mode:") {
		t.Errorf("the default mode is written:\n%s", b)
	}
	if j, err := decode("j", []byte(base+"check:\n  command: x\n  mode: each\n")); err != nil || Validate(j) == nil {
		t.Errorf("a bad mode: %v", err)
	}
}

func TestSpreadSetting(t *testing.T) {
	dir := t.TempDir()
	j, err := Decode("j", []byte("kind: command\nschedule: \"0 * * * *\"\nworkdir: "+dir+"\ncommand: \"true\"\nspread: 15m\n"))
	if err != nil {
		t.Fatal(err)
	}
	if j.Spread != 15*time.Minute {
		t.Errorf("spread = %s", j.Spread)
	}
	b, err := encode(j, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "spread: 15m\n") {
		t.Errorf("file:\n%s", b)
	}
	j.Spread = 0
	if b, _ = encode(j, nil); strings.Contains(string(b), "spread") {
		t.Errorf("no spread written:\n%s", b)
	}
	for _, c := range []struct{ sched, spread string }{
		{"0 * * * *", "90s"},             // whole minutes
		{"0 * * * *", "25h"},             // up to 24h
		{"within 1h", "10m"},             // not for within
		{"once 2099-01-02 10:00", "10m"}, // nor once
	} {
		if _, err := Decode("j", []byte("kind: command\nschedule: \""+c.sched+"\"\nworkdir: "+dir+"\ncommand: \"true\"\nspread: "+c.spread+"\n")); err == nil || !strings.Contains(err.Error(), "spread") {
			t.Errorf("%s with spread %s: err = %v", c.sched, c.spread, err)
		}
	}
}

// A file keeps the sandbox of a job: sandbox: {} for the defaults, which is
// not the same as no sandbox.
func TestSandboxFile(t *testing.T) {
	base := "kind: prompt\nschedule: daily 09:00\nworkdir: /tmp\nprompt: hi\n"
	for _, tc := range []struct {
		file string
		want *store.Sandbox
	}{
		{"", nil},
		{"sandbox: {}\n", &store.Sandbox{}},
		{"sandbox:\n  read: [~/.gitconfig]\n  write: [out]\n  network: [api.github.com]\n  allow_bash: true\n",
			&store.Sandbox{Read: []string{"~/.gitconfig"}, Write: []string{"out"}, Network: []string{"api.github.com"}, AllowBash: true}},
	} {
		j, err := decode("j", []byte(base+tc.file))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(j.Sandbox, tc.want) {
			t.Errorf("%q: sandbox = %+v, want %+v", tc.file, j.Sandbox, tc.want)
		}
		b, err := encode(j, nil)
		if err != nil {
			t.Fatal(err)
		}
		back, err := decode("j", b)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(back.Sandbox, tc.want) {
			t.Errorf("%q: round trip = %+v, want %+v:\n%s", tc.file, back.Sandbox, tc.want, b)
		}
	}

	t.Run("change in place", func(t *testing.T) {
		old := base + "# keep the job in its directory\nsandbox:\n  network: [api.github.com] # for gh\n"
		j, err := decode("j", []byte(old))
		if err != nil {
			t.Fatal(err)
		}
		j.Sandbox.Read = []string{"~/.config/gh"}
		b, err := encode(j, []byte(old))
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		// The comments of the key stay; the value is written anew, as for
		// check and retry.
		for _, want := range []string{"# keep the job in its directory\nsandbox:\n", "read: [~/.config/gh]\n", "network: [api.github.com]\n"} {
			if !strings.Contains(s, want) {
				t.Errorf("file lacks %q:\n%s", want, s)
			}
		}
		j.Sandbox = nil
		if b, err = encode(j, []byte(old)); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "sandbox") {
			t.Errorf("the sandbox taken out is still there:\n%s", b)
		}
	})
}
