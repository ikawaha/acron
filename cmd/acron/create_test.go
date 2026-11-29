package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genjobs "github.com/ikawaha/acron/gen/jobs"
)

// captureStdout runs f with stdout written to a buffer.
func captureStdout(t *testing.T, f func() error) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	old := stdout
	stdout = &buf
	defer func() { stdout = old }()
	err := f()
	return buf.String(), err
}

func TestCreate(t *testing.T) {
	cfg := testConfig(t)
	startDaemon(t, cfg)
	c, err := newClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	get := func(name string) *genjobs.Job {
		t.Helper()
		d, err := c.Get(context.Background(), &genjobs.GetPayload{Name: name, Runs: 1})
		if err != nil {
			t.Fatal(err)
		}
		return d.Job
	}
	work := t.TempDir()
	t.Chdir(work)

	// From flags, given after the name too; the workdir is the current
	// directory.
	out, err := captureStdout(t, func() error {
		return cmdCreate(cfg, []string{"backup", "-schedule", "daily 03:00", "-command", "./backup.sh", "-tag", "b,nightly", "-timeout", "1h", "-paused"})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"created backup (" + filepath.Join(cfg.JobsDir(), "backup.yaml") + ")", "schedule", "paused"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	j := get("backup")
	if j.Workdir != work && !sameDir(j.Workdir, work) || *j.Command != "./backup.sh" || j.TimeoutMinutes != 60 || j.Enabled || strings.Join(j.Tags, ",") != "b,nightly" {
		t.Errorf("job from flags = %+v", j)
	}

	// From a file, named after it: tools: [] is sent as no built-in tools.
	file := filepath.Join(t.TempDir(), "review.yaml")
	if err := os.WriteFile(file, []byte("# reviews\nkind: prompt\nschedule: every 2h\nworkdir: sub\nprompt: review\ntools: []\nallowed_tools: [mcp__ebira__get_note]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(work, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error { return cmdCreate(cfg, []string{"-f", file}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "next") {
		t.Errorf("output lacks the next runs:\n%s", out)
	}
	j = get("review")
	if !sameDir(j.Workdir, filepath.Join(work, "sub")) || j.DefaultTools == nil || *j.DefaultTools || len(j.Tools) != 0 || !j.Enabled {
		t.Errorf("job from the file = %+v (default tools %v)", j, j.DefaultTools)
	}

	for _, args := range [][]string{
		{"backup", "-schedule", "daily 03:00", "-command", "x"}, // exists
		{"other", "-schedule", "daily 25:00", "-command", "x"},  // bad schedule
		{"other", "-schedule", "daily 03:00"},                   // no command
		{"other", "-schedule", "daily 03:00", "-command", "x", "-prompt", "y"},
		{"other", "-schedule", "daily 03:00", "-command", "x", "-allowed-tools", "Read"},
		{"-f", file, "-schedule", "daily 03:00"},      // flags with a file
		{"-f", "-"},                                   // no name for stdin
		{"-schedule", "daily 03:00", "-command", "x"}, // no name
	} {
		if _, err := captureStdout(t, func() error { return cmdCreate(cfg, args) }); err == nil {
			t.Errorf("create %q: no error", args)
		}
	}
}

// sameDir reports whether two paths are the same directory, as the temporary
// directory of macOS is also under /private.
func sameDir(a, b string) bool {
	fa, err1 := os.Stat(a)
	fb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(fa, fb)
}

func TestFmt(t *testing.T) {
	cfg := testConfig(t)
	work := t.TempDir()
	jobs, groups := cfg.JobsDir(), cfg.GroupsDir()
	for _, d := range []string{jobs, groups} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, s string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	good := "kind: command\nschedule: daily 09:00\nworkdir: " + work + "\ncommand: \"true\"\n"
	write(filepath.Join(jobs, "good.yaml"), good, 0o600)
	write(filepath.Join(jobs, "loose.yaml"), "kind: command # a comment\nschedule: daily 09:00\nworkdir: "+work+"\ncommand: true\ntimeout: 120m\n", 0o640)
	write(filepath.Join(groups, "api.yaml"), "max_concurrent: 1\nmin_gap: 60s\n", 0o600)
	write(filepath.Join(jobs, ".hidden.yaml"), "not: a job\n", 0o600)

	// -check writes nothing, and fails for the files not in the form.
	out, err := captureStdout(t, func() error { return cmdFmt(cfg, []string{"-check"}) })
	if err == nil {
		t.Error("fmt -check of files not in the form: no error")
	}
	if want := filepath.Join(groups, "api.yaml") + "\n" + filepath.Join(jobs, "loose.yaml") + "\n"; out != want {
		t.Errorf("fmt -check listed\n%s\nwant\n%s", out, want)
	}
	b, _ := os.ReadFile(filepath.Join(jobs, "loose.yaml"))
	if !strings.Contains(string(b), "120m") {
		t.Errorf("fmt -check wrote the file:\n%s", b)
	}

	// fmt writes them, keeping the comments and the mode.
	if _, err := captureStdout(t, func() error { return cmdFmt(cfg, nil) }); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(jobs, "loose.yaml"))
	if want := "kind: command # a comment\nschedule: daily 09:00\nworkdir: " + work + "\ncommand: \"true\"\ntimeout: 2h\n"; string(b) != want {
		t.Errorf("formatted file =\n%s\nwant\n%s", b, want)
	}
	if fi, _ := os.Stat(filepath.Join(jobs, "loose.yaml")); fi.Mode().Perm() != 0o640 && os.PathSeparator == '/' {
		t.Errorf("mode = %v", fi.Mode().Perm())
	}
	b, _ = os.ReadFile(filepath.Join(groups, "api.yaml"))
	if string(b) != "max_concurrent: 1\nmin_gap: 1m\n" {
		t.Errorf("formatted group =\n%s", b)
	}
	if _, err := captureStdout(t, func() error { return cmdFmt(cfg, []string{"-check"}) }); err != nil {
		t.Errorf("fmt -check after fmt: %v", err)
	}

	// -no-workdir: a workdir of another machine, as in CI.
	elsewhere := filepath.Join(work, "elsewhere.yaml")
	write(elsewhere, "kind: command\nschedule: daily 09:00\nworkdir: "+filepath.Join(work, "gone")+"\ncommand: x\n", 0o600)
	if _, err := captureStdout(t, func() error { return cmdFmt(cfg, []string{"-check", elsewhere}) }); err == nil {
		t.Error("fmt -check of a workdir not here: no error")
	}
	if _, err := captureStdout(t, func() error { return cmdFmt(cfg, []string{"-check", "-no-workdir", elsewhere}) }); err != nil {
		t.Errorf("fmt -check -no-workdir: %v", err)
	}

	// A file that cannot be used is told of and left as it is.
	bad := filepath.Join(work, "bad.yaml")
	write(bad, "kind: command\nschedule: daily 25:00\nworkdir: "+work+"\ncommand: x\n", 0o600)
	if _, err := captureStdout(t, func() error { return cmdFmt(cfg, []string{bad}) }); err == nil {
		t.Error("fmt of a file that cannot be used: no error")
	}
}
