package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/service"
	"github.com/ikawaha/acron/internal/store"
)

// cmdFmt checks job and group files, and lists those not in the form acron
// writes them; with -w, it writes them so, keeping their comments and the
// order of their fields. It reads the files only, so it works while the
// daemon is down.
func cmdFmt(cfg *config.Config, args []string) error {
	fset := flag.NewFlagSet("fmt", flag.ContinueOnError)
	write := fset.Bool("w", false, "write the files not in the form in it; without it, fmt lists them and exits with 1 if there are any")
	noWorkdir := fset.Bool("no-workdir", false, "do not check that the workdir of a job is a directory on this machine, as for files checked elsewhere, such as in CI")
	if err := fset.Parse(args); err != nil {
		return err
	}
	paths := fset.Args()
	if len(paths) == 0 {
		paths = []string{cfg.JobsDir(), cfg.GroupsDir()}
	}
	files, allGroups, err := fmtFiles(paths, len(fset.Args()) == 0)
	if err != nil {
		return err
	}
	lang, err := cfg.Lang()
	if err != nil {
		lang = "en"
	}
	r := &fmtRun{write: *write, checkWorkdir: !*noWorkdir, now: time.Now(), lang: lang, ids: map[int64]string{}}
	if allGroups {
		r.groups = map[string]*store.Group{}
	}
	// The groups first: the jobs are checked with them.
	slices.SortStableFunc(files, func(a, b fmtTarget) int {
		switch {
		case a.group == b.group:
			return 0
		case a.group:
			return -1
		}
		return 1
	})
	var bad, unformatted int
	for _, f := range files {
		changed, warns, err := r.file(f)
		for _, w := range warns {
			fmt.Fprintf(stderr, "%s: warning: %s\n", f.path, w)
		}
		switch {
		case err != nil:
			fmt.Fprintf(stderr, "%s: %v\n", f.path, err)
			bad++
		case changed:
			fmt.Fprintln(stdout, f.path)
			unformatted++
		}
	}
	switch {
	case bad > 0:
		return fmt.Errorf("%s cannot be used", plural(bad, "file"))
	case !r.write && unformatted > 0:
		return fmt.Errorf("%s not in the form: acron fmt -w writes them so", plural(unformatted, "file"))
	}
	return nil
}

// fmtRun is what fmt knows from the files it read before.
type fmtRun struct {
	write, checkWorkdir bool
	now                 time.Time
	lang                string
	// groups are the groups of the files read, when a directory of groups
	// is formatted: then the jobs are checked against their groups. A group
	// whose file cannot be used is there with no limits, as the daemon keeps
	// its last good definition, which fmt does not know.
	groups map[string]*store.Group
	ids    map[int64]string // the job files read, by their IDs
}

// file formats a file, and reports whether it was not in the form, and the
// warnings of its job. With write, it writes it in the form.
func (r *fmtRun) file(f fmtTarget) (bool, []string, error) {
	b, err := os.ReadFile(f.path)
	if err != nil {
		return false, nil, err
	}
	name := strings.TrimSuffix(filepath.Base(f.path), catalog.Ext)
	var (
		out   []byte
		warns []string
	)
	if f.group {
		var g *store.Group
		g, out, err = catalog.FormatGroup(name, b)
		if r.groups != nil {
			if err != nil {
				g = &store.Group{Name: name, MaxConcurrent: math.MaxInt}
			}
			r.groups[name] = g
		}
	} else {
		var j *store.Job
		if j, out, err = catalog.Format(name, b, r.checkWorkdir); err == nil {
			warns, err = r.job(f.path, j)
		}
	}
	if err != nil {
		return false, warns, err
	}
	if bytes.Equal(out, b) {
		return false, warns, nil
	}
	if !r.write {
		return true, warns, nil
	}
	return true, warns, replaceFile(f.path, b, out)
}

// job checks what the daemon checks of a job besides its file: its
// blackouts with those of its groups, and the time of the once schedule of a
// new job. It returns the warnings of the job, as create_job tells them,
// and of an ID that another file has too.
func (r *fmtRun) job(path string, j *store.Job) ([]string, error) {
	if err := catalog.CheckBlackouts(j, r.groups, r.now); err != nil {
		return nil, err
	}
	if j.ID == 0 && !j.Schedule.IsWithin() {
		// A new job runs on schedule from now, which a passed time cannot.
		next, err := schedule.Next(j.Schedule, r.now)
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, fmt.Errorf("the time of the once schedule, %s, has passed: the daemon does not take the job", j.Schedule.At[0])
		}
	}
	warns := service.Warnings(j, r.groups, r.lang)
	if j.ID != 0 {
		if other, ok := r.ids[j.ID]; ok {
			warns = append(warns, fmt.Sprintf("id %d is also the id of %s: the daemon gives one of them a new id, and writes it into its file", j.ID, other))
		} else {
			r.ids[j.ID] = path
		}
	}
	return warns, nil
}

func plural(n int, s string) string {
	if n == 1 {
		return "1 " + s
	}
	return fmt.Sprintf("%d %ss", n, s)
}

// fmtTarget is a file to format, and whether it is of a group.
type fmtTarget struct {
	path  string
	group bool
}

// fmtFiles lists the files to format: the files given, and the .yaml files
// in the directories given. A file in a directory named groups is of a
// group; the others are of jobs. It reports whether a directory of groups
// is given, whose files are then all the groups there are. A directory that
// does not exist is skipped when missingOK, and its groups are none.
func fmtFiles(paths []string, missingOK bool) ([]fmtTarget, bool, error) {
	var (
		files     []fmtTarget
		allGroups bool
	)
	for _, p := range paths {
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) && missingOK {
			allGroups = allGroups || isGroupDir(p)
			continue
		}
		if err != nil {
			return nil, false, err
		}
		if !fi.IsDir() {
			files = append(files, fmtTarget{p, isGroupDir(filepath.Dir(p))})
			continue
		}
		allGroups = allGroups || isGroupDir(p)
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, false, err
		}
		for _, e := range entries {
			n := e.Name()
			if e.IsDir() || strings.HasPrefix(n, ".") || filepath.Ext(n) != catalog.Ext {
				continue
			}
			files = append(files, fmtTarget{filepath.Join(p, n), isGroupDir(p)})
		}
	}
	slices.SortStableFunc(files, func(a, b fmtTarget) int { return strings.Compare(a.path, b.path) })
	return slices.CompactFunc(files, func(a, b fmtTarget) bool { return a.path == b.path }), allGroups, nil
}

func isGroupDir(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	return filepath.Base(abs) == "groups"
}

// replaceFile replaces the content old of a file with b at once, keeping
// its mode. It writes nothing if the file changed since it was read, such
// as by the daemon.
func replaceFile(path string, old, b []byte) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	dir, base := filepath.Split(path)
	tmp, err := os.CreateTemp(dir, "."+base+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), fi.Mode().Perm()); err != nil {
		return err
	}
	if now, err := os.ReadFile(path); err != nil {
		return err
	} else if !bytes.Equal(now, old) {
		return errors.New("the file changed while it was formatted: run acron fmt again")
	}
	return os.Rename(tmp.Name(), path)
}
