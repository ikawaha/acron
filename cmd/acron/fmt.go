package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/config"
)

// cmdFmt checks job and group files, and writes them in the form acron
// writes them, keeping their comments and the order of their fields. It
// reads the files only, so it works while the daemon is down.
func cmdFmt(cfg *config.Config, args []string) error {
	fset := flag.NewFlagSet("fmt", flag.ContinueOnError)
	check := fset.Bool("check", false, "write nothing: list the files not in the form, and exit with 1 if there are any")
	noWorkdir := fset.Bool("no-workdir", false, "do not check that the workdir of a job is a directory on this machine, as for files checked elsewhere, such as in CI")
	if err := fset.Parse(args); err != nil {
		return err
	}
	paths := fset.Args()
	if len(paths) == 0 {
		paths = []string{cfg.JobsDir(), cfg.GroupsDir()}
	}
	files, err := fmtFiles(paths, len(fset.Args()) == 0)
	if err != nil {
		return err
	}
	var bad, unformatted int
	for _, f := range files {
		changed, err := fmtFile(f, *check, !*noWorkdir)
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
	case *check && unformatted > 0:
		return fmt.Errorf("%s not in the form: run acron fmt to write them so", plural(unformatted, "file"))
	}
	return nil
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
// group; the others are of jobs. A directory that does not exist is
// skipped when missingOK.
func fmtFiles(paths []string, missingOK bool) ([]fmtTarget, error) {
	var files []fmtTarget
	for _, p := range paths {
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) && missingOK {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			files = append(files, fmtTarget{p, isGroupDir(filepath.Dir(p))})
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, err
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
	return slices.CompactFunc(files, func(a, b fmtTarget) bool { return a.path == b.path }), nil
}

func isGroupDir(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	return filepath.Base(abs) == "groups"
}

// fmtFile formats a file, and reports whether it was not in the form. With
// check, it writes nothing. Without checkWorkdir, the workdir of a job need
// not be a directory on this machine.
func fmtFile(f fmtTarget, check, checkWorkdir bool) (bool, error) {
	b, err := os.ReadFile(f.path)
	if err != nil {
		return false, err
	}
	name := strings.TrimSuffix(filepath.Base(f.path), catalog.Ext)
	var out []byte
	if f.group {
		out, err = catalog.FormatGroup(name, b)
	} else {
		out, err = catalog.Format(name, b, checkWorkdir)
	}
	if err != nil {
		return false, err
	}
	if bytes.Equal(out, b) {
		return false, nil
	}
	if check {
		return true, nil
	}
	return true, replaceFile(f.path, b, out)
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
