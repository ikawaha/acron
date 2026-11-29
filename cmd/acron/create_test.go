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

	// Without -w, fmt writes nothing, and fails for the files not in the form.
	out, err := captureStdout(t, func() error { return cmdFmt(cfg, nil) })
	if err == nil {
		t.Error("fmt of files not in the form: no error")
	}
	if want := filepath.Join(groups, "api.yaml") + "\n" + filepath.Join(jobs, "loose.yaml") + "\n"; out != want {
		t.Errorf("fmt listed\n%s\nwant\n%s", out, want)
	}
	b, _ := os.ReadFile(filepath.Join(jobs, "loose.yaml"))
	if !strings.Contains(string(b), "120m") {
		t.Errorf("fmt wrote the file:\n%s", b)
	}

	// fmt -w writes them, keeping the comments and the mode.
	if _, err := captureStdout(t, func() error { return cmdFmt(cfg, []string{"-w"}) }); err != nil {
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
	if _, err := captureStdout(t, func() error { return cmdFmt(cfg, nil) }); err != nil {
		t.Errorf("fmt after fmt: %v", err)
	}

	// -no-workdir: a workdir of another machine, as in CI.
	elsewhere := filepath.Join(work, "elsewhere.yaml")
	write(elsewhere, "kind: command\nschedule: daily 09:00\nworkdir: "+filepath.Join(work, "gone")+"\ncommand: x\n", 0o600)
	if _, err := captureStdout(t, func() error { return cmdFmt(cfg, []string{elsewhere}) }); err == nil {
		t.Error("fmt of a workdir not here: no error")
	}
	if _, err := captureStdout(t, func() error { return cmdFmt(cfg, []string{"-no-workdir", elsewhere}) }); err != nil {
		t.Errorf("fmt -no-workdir: %v", err)
	}

	// A file that cannot be used is told of and left as it is, with -w too.
	bad := filepath.Join(work, "bad.yaml")
	badContent := "kind: command\nschedule: daily 25:00\nworkdir: " + work + "\ncommand: true\n"
	write(bad, badContent, 0o600)
	if _, _, err := captureOutput(t, func() error { return cmdFmt(cfg, []string{"-w", bad}) }); err == nil {
		t.Error("fmt -w of a file that cannot be used: no error")
	}
	if b, _ := os.ReadFile(bad); string(b) != badContent {
		t.Errorf("fmt -w wrote a file that cannot be used:\n%s", b)
	}
}

// captureOutput runs f with stdout and stderr written to buffers.
func captureOutput(t *testing.T, f func() error) (string, string, error) {
	t.Helper()
	var errBuf bytes.Buffer
	old := stderr
	stderr = &errBuf
	defer func() { stderr = old }()
	out, err := captureStdout(t, f)
	return out, errBuf.String(), err
}

// TestFmtChecks: fmt checks what the daemon checks besides a file, and
// tells the warnings of the jobs.
func TestFmtChecks(t *testing.T) {
	t.Setenv("ACRON_LANG", "en")
	cfg := testConfig(t)
	root, work := t.TempDir(), t.TempDir()
	jobs, groups := filepath.Join(root, "jobs"), filepath.Join(root, "groups")
	for _, d := range []string{jobs, groups} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	job := func(name, rest string) string {
		path := filepath.Join(jobs, name+".yaml")
		write(path, "kind: command\nworkdir: "+work+"\ncommand: \"true\"\n"+rest)
		return path
	}
	write(filepath.Join(groups, "night.yaml"), "max_concurrent: 1\nblackout: [\"00:00-12:00\"]\n")
	write(filepath.Join(groups, "broken.yaml"), "max_concurrent: 0\n")
	ok := job("ok", "schedule: daily 13:00\ngroups: [night]\n")
	allDay := job("all-day", "schedule: daily 09:00\nblackout: [\"00:00-24:00\"]\n")
	withGroup := job("with-group", "schedule: daily 13:00\ngroups: [night]\nblackout: [\"12:00-24:00\"]\n")
	passed := job("passed", "schedule: once 2020-01-02 10:00\n")
	ran := job("ran", "id: 5\nschedule: once 2020-01-02 10:00\n")
	undefined := job("undefined", "schedule: daily 13:00\ngroups: [nowhere]\n")
	heavy := job("heavy", "schedule: daily 13:00\ngroups: [night]\nweight: 2\n")
	inBroken := job("in-broken", "schedule: daily 13:00\ngroups: [broken]\nweight: 3\n")
	copied := job("copied", "id: 5\nschedule: daily 13:00\n")
	risky := filepath.Join(jobs, "risky.yaml")
	write(risky, "kind: prompt\nworkdir: "+work+"\nprompt: review\nschedule: daily 13:00\nallowed_tools: [Bash]\ncheck: {command: gh pr list}\n")

	_, errs, err := captureOutput(t, func() error { return cmdFmt(cfg, []string{jobs, groups}) })
	if err == nil {
		t.Error("fmt: no error")
	}
	lines := map[string]string{}
	for l := range strings.SplitSeq(strings.TrimSpace(errs), "\n") {
		path, msg, _ := strings.Cut(l, ": ")
		lines[path] += msg + "\n"
	}
	for path, want := range map[string]string{
		allDay:                               "cover all the time",
		withGroup:                            "cover all the time",
		passed:                               "has passed",
		undefined:                            "warning: group nowhere is not defined",
		heavy:                                "warning: the job takes 2 slots",
		ran:                                  "warning: id 5 is also the id of " + copied, // read after it
		risky:                                "warning: the items of the check are data from outside",
		filepath.Join(groups, "broken.yaml"): "max_concurrent 0",
	} {
		if !strings.Contains(lines[path], want) {
			t.Errorf("%s: want %q in\n%s", filepath.Base(path), want, lines[path])
		}
	}
	for _, path := range []string{ok, copied, inBroken} {
		if lines[path] != "" {
			t.Errorf("%s: %s", filepath.Base(path), lines[path])
		}
	}

	// Without the directory of groups, the checks that need them are left
	// out: the group is not told of as undefined, and its blackout does not
	// count.
	_, errs, _ = captureOutput(t, func() error { return cmdFmt(cfg, []string{undefined, withGroup}) })
	if errs != "" {
		t.Errorf("without the groups:\n%s", errs)
	}
}
