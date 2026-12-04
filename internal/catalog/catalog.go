// Package catalog keeps the job definitions as YAML files, one per job, and
// the index of them in the store up to date.
//
// The files are the source of the definitions: the API writes them, and so
// may the user, with an editor or git. The index in the store (see package
// store) is what the scheduler and the API read; Sync brings it in line with
// the files, and Watch does so whenever they change. A file that cannot be
// read is recorded as a file error, and its job keeps running with its last
// good definition.
package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fsnotify/fsnotify"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// Errors of the writes from the API.
var (
	// ErrExists is returned by Create when a job or a file has the name.
	ErrExists = errors.New("a job with the name exists")
	// ErrChanged is returned by Update when the file changed on disk since
	// it was indexed: the change from the API would overwrite it.
	ErrChanged = errors.New("the job file changed on disk")
	// ErrStale is returned by Update when the job is not of the version the
	// caller read: it changed since.
	ErrStale = errors.New("the job changed since it was read")
)

const (
	// settle is how long Watch waits after a change of the files before it
	// reads them, so that the steps of one save are read together.
	settle = 200 * time.Millisecond
	// rescan is how often Watch reads the files without being told of a
	// change, in case a change was not reported.
	rescan = time.Minute
)

// Catalog keeps the job files in a directory, the group files in another,
// and their index in a store.
type Catalog struct {
	dir       string // job files
	groupsDir string // group files
	store     *store.Store
	log       *slog.Logger
	now       func() time.Time

	mu       sync.Mutex // serializes Sync and the writes
	onChange func()
}

// New creates a catalog of the job files in dir and the group files in groupsDir.
func New(dir, groupsDir string, st *store.Store, log *slog.Logger) *Catalog {
	return &Catalog{dir: dir, groupsDir: groupsDir, store: st, log: log, now: func() time.Time { return time.Now().Round(0) }}
}

// OnChange sets a function called after Sync changed a job, such as Wake of
// the scheduler.
func (c *Catalog) OnChange(f func()) { c.onChange = f }

// Path returns the path of the file of a job.
func (c *Catalog) Path(name string) string { return filepath.Join(c.dir, name+Ext) }

// Validate checks a job before it is saved, and puts its schedule in the
// canonical form.
func Validate(j *store.Job) error { return validate(j, true) }

// validate is Validate; without checkWorkdir, it does not look whether the
// workdir is a directory on this machine.
func validate(j *store.Job, checkWorkdir bool) error {
	if !ValidName(j.Name) {
		return fmt.Errorf("job name %q: use a-z, 0-9, _ and -, up to 64 characters, starting with a letter or digit", j.Name)
	}
	spec, err := schedule.Normalize(j.Schedule)
	if err != nil {
		return err
	}
	j.Schedule = spec
	switch j.Kind {
	case store.KindPrompt:
		if j.Prompt == "" {
			return errors.New("a job of kind prompt needs a prompt")
		}
		if err := j.ValidAgentArgs(); err != nil {
			return err
		}
	case store.KindCommand:
		if j.Command == "" {
			return errors.New("a job of kind command needs a command")
		}
		// The settings of claude would be ignored: say so rather than run
		// without the limits the job seems to have.
		var agent []string
		for name, set := range map[string]bool{
			"prompt": j.Prompt != "", "allowed_tools": len(j.AllowedTools) > 0, "disallowed_tools": len(j.DisallowedTools) > 0,
			"tools": j.Tools != nil, "model": j.Model != "", "permission_mode": j.PermissionMode != "", "sandbox": j.Sandbox != nil,
			"on_denied": j.OnDenied != "",
		} {
			if set {
				agent = append(agent, name)
			}
		}
		if len(agent) > 0 {
			slices.Sort(agent)
			return fmt.Errorf("%s: only a job of kind prompt (claude) takes these; a command job would ignore them", strings.Join(agent, ", "))
		}
	default:
		return fmt.Errorf("kind %q: use prompt or command", j.Kind)
	}
	seen := map[string]bool{}
	for _, g := range j.Groups {
		if !ValidName(g) {
			return fmt.Errorf("group %q: a group name uses a-z, 0-9, _ and -, up to 64 characters, starting with a letter or digit", g)
		}
		if seen[g] {
			return fmt.Errorf("group %q is listed twice", g)
		}
		seen[g] = true
	}
	if err := ValidTags(j.Tags); err != nil {
		return err
	}
	if j.MaxWait != 0 && (j.MaxWait < time.Minute || j.MaxWait > 7*24*time.Hour || j.MaxWait%time.Second != 0) {
		return fmt.Errorf("max_wait %s: give whole seconds from 1m to 168h (7 days)", FormatDuration(j.MaxWait))
	}
	if j.MaxWait != 0 && j.Schedule.IsWithin() {
		return errors.New("max_wait: a job of a within schedule is not dropped for waiting; past its deadline it is overdue and starts first")
	}
	if j.Spread != 0 && (j.Spread < time.Minute || j.Spread > 24*time.Hour || j.Spread%time.Minute != 0) {
		return fmt.Errorf("spread %s: give whole minutes from 1m to 24h", FormatDuration(j.Spread))
	}
	if j.Spread != 0 && (j.Schedule.IsWithin() || j.Schedule.IsOnce()) {
		return fmt.Errorf("spread: a job of a %s schedule takes none; it is for the times of a schedule that repeats", j.Schedule.Type)
	}
	if j.StopGrace != 0 && (j.StopGrace < time.Second || j.StopGrace > MaxStopGrace || j.StopGrace%time.Second != 0) {
		return fmt.Errorf("stop_grace %s: give whole seconds from 1s to %s", FormatDuration(j.StopGrace), FormatDuration(MaxStopGrace))
	}
	if j.History < 0 || j.History > MaxHistory {
		return fmt.Errorf("history %d: give the number of runs to keep, from 1 to %d", j.History, MaxHistory)
	}
	if j.HistoryDays < 0 || j.HistoryDays > MaxHistoryDays {
		return fmt.Errorf("history_days %d: give the days to keep the older runs for, from 1 to %d", j.HistoryDays, MaxHistoryDays)
	}
	if err := validRetry(j); err != nil {
		return err
	}
	if err := validCheck(j.Check); err != nil {
		return err
	}
	if j.Blackout, err = schedule.NormalizeBlackout(j.Blackout); err != nil {
		return err
	}
	if j.Quiet && j.NotifyCommand != "" {
		return errors.New("notify_command: the job says notify: false, so the command would never run")
	}
	if j.NotifyOn, err = normalizeNotifyOn(j.NotifyOn); err != nil {
		return err
	}
	if j.Quiet && len(j.NotifyOn) > 0 {
		return errors.New("notify_on: the job says notify: false, so it tells of no run; take one of them out")
	}
	switch j.OnDenied {
	case "", store.OnDeniedWarn, store.OnDeniedFail:
	default:
		return fmt.Errorf("on_denied %q: use warn (the run ends as claude says; the default) or fail (a denied tool fails the run)", j.OnDenied)
	}
	if j.Weight == 0 {
		j.Weight = 1
	}
	if j.Weight < 1 {
		return fmt.Errorf("weight %d: give 1 or more", j.Weight)
	}
	switch j.CatchUp {
	case store.CatchUpOnce, store.CatchUpSkip:
	default:
		return fmt.Errorf("catch_up %q: use once or skip", j.CatchUp)
	}
	if !filepath.IsAbs(j.Workdir) {
		return fmt.Errorf("workdir %q is not an absolute path", j.Workdir)
	}
	if !checkWorkdir {
		return nil
	}
	if fi, err := os.Stat(j.Workdir); err != nil || !fi.IsDir() {
		return fmt.Errorf("workdir %q is not a directory", j.Workdir)
	}
	// The places of the sandbox are of this machine, as the workdir is.
	if j.Kind == store.KindPrompt && j.Sandbox != nil {
		g, err := store.DefaultGuard()
		if err != nil {
			return err
		}
		return j.Sandbox.Check(j.Workdir, g)
	}
	return nil
}

// maxTagLen is the longest tag, in characters.
const maxTagLen = 64

// ValidTags checks the tags of a job: each is 1 to 64 characters of any
// script, without spaces or commas, which separate tags where they are
// typed in, and none is listed twice.
func ValidTags(tags []string) error {
	seen := map[string]bool{}
	for _, t := range tags {
		if t == "" || utf8.RuneCountInString(t) > maxTagLen || strings.ContainsFunc(t, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
			return fmt.Errorf("tag %q: give 1 to %d characters without spaces or commas", t, maxTagLen)
		}
		if seen[t] {
			return fmt.Errorf("tag %q is listed twice", t)
		}
		seen[t] = true
	}
	return nil
}

// ImportLegacy writes out the jobs of a database from before the job files,
// and returns how many it wrote. A file that exists is left as it is.
func (c *Catalog) ImportLegacy(ctx context.Context) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	jobs, err := c.store.LegacyJobs(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, j := range jobs {
		if _, err := os.Stat(c.Path(j.Name)); err == nil {
			c.log.Warn("job file exists; not overwritten by the job from the database", "job", j.Name)
			continue
		}
		b, err := encode(j, nil)
		if err != nil {
			return n, err
		}
		if _, err := c.write(j.Name, b); err != nil {
			return n, err
		}
		n++
	}
	if jobs == nil {
		return 0, nil
	}
	return n, c.store.DropLegacyJobs(ctx)
}

// Sync brings the index in line with the files.
func (c *Catalog) Sync(ctx context.Context) error {
	c.mu.Lock()
	changed, err := c.sync(ctx)
	c.mu.Unlock()
	if changed && c.onChange != nil {
		c.onChange()
	}
	return err
}

// Watch syncs whenever the files change, until ctx is canceled.
func (c *Catalog) Watch(ctx context.Context) error {
	var events <-chan fsnotify.Event
	var errs <-chan error
	w, err := fsnotify.NewWatcher()
	if err == nil {
		defer w.Close()
		err = w.Add(c.dir)
		if err == nil {
			err = w.Add(c.groupsDir)
		}
		events, errs = w.Events, w.Errors
	}
	if err != nil {
		c.log.Warn("cannot watch the job files; reading them every minute", "dir", c.dir, "err", err)
	}
	settled := time.NewTimer(settle)
	settled.Stop()
	tick := time.NewTicker(rescan)
	defer tick.Stop()
	sync := func() {
		if err := c.Sync(ctx); err != nil && ctx.Err() == nil {
			c.log.Error("read job files", "err", err)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-events:
			if _, ok := jobName(filepath.Base(ev.Name)); ok {
				settled.Reset(settle)
			}
		case err := <-errs:
			c.log.Warn("watch job files", "err", err)
			settled.Reset(settle)
		case <-settled.C:
			sync()
		case <-tick.C:
			sync()
		}
	}
}

// jobName returns the name of the job of a file in the directory, and false
// for other files, such as the temporary ones of write.
func jobName(base string) (string, bool) {
	if strings.HasPrefix(base, ".") || filepath.Ext(base) != Ext {
		return "", false
	}
	return strings.TrimSuffix(base, Ext), true
}

// invalidFile is a job file that cannot be used as it is.
type invalidFile struct{ err error }

func (e *invalidFile) Error() string { return e.err.Error() }

func invalid(format string, args ...any) error { return &invalidFile{fmt.Errorf(format, args...)} }

type dirFile struct {
	name string
	info fs.FileInfo
}

func (c *Catalog) sync(ctx context.Context) (bool, error) {
	groupsChanged, err := c.syncGroups(ctx)
	if err != nil {
		return false, err
	}
	changed, err := c.syncJobs(ctx)
	return changed || groupsChanged, err
}

func (c *Catalog) syncJobs(ctx context.Context) (bool, error) {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return false, err
	}
	indexed, err := c.store.IndexedFiles(ctx)
	if err != nil {
		return false, err
	}
	byName := map[string]store.IndexedFile{}
	for _, ix := range indexed {
		byName[ix.Name] = ix
	}

	var files []dirFile
	present := map[string]bool{}
	for _, e := range entries {
		name, ok := jobName(e.Name())
		if !ok || e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, dirFile{name, info})
		present[name] = true
	}

	// owner tells which file has which ID. The files that did not change
	// keep theirs; of the others, the first to claim an ID gets it, and a
	// copy of a file gets a new one.
	owner := map[int64]string{}
	var todo []dirFile
	for _, f := range files {
		ix, ok := byName[f.name]
		if ok && ix.Path == f.name+Ext && ix.Size == f.info.Size() && ix.ModTime == f.info.ModTime().UnixNano() {
			owner[ix.ID] = f.name
			continue
		}
		todo = append(todo, f)
	}

	changed := false
	for _, f := range todo {
		ch, err := c.load(ctx, f.name, byName, owner)
		var bad *invalidFile
		switch {
		case errors.As(err, &bad):
			c.log.Warn("job file not used", "file", c.Path(f.name), "err", bad.err)
			if err := c.store.SetFileError(ctx, f.name, bad.Error()); err != nil {
				return changed, err
			}
			if ix, ok := byName[f.name]; ok {
				if _, taken := owner[ix.ID]; !taken {
					owner[ix.ID] = f.name // keeps its last good definition
				}
			}
			continue
		case err != nil:
			return changed, err
		}
		if err := c.store.ClearFileError(ctx, f.name); err != nil {
			return changed, err
		}
		changed = changed || ch
	}

	for _, ix := range indexed {
		if present[ix.Name] {
			continue
		}
		if _, ok := owner[ix.ID]; ok {
			continue // renamed: the entry is the new file's now
		}
		c.log.Info("job file removed; the job no longer runs", "job", ix.Name, "id", ix.ID)
		if err := c.store.UnindexJob(ctx, ix.ID); err != nil {
			return changed, err
		}
		changed = true
	}

	ferrs, err := c.store.FileErrors(ctx)
	if err != nil {
		return changed, err
	}
	for _, e := range ferrs {
		if !present[e.Name] && !isGroupError(e.Name) {
			if err := c.store.ClearFileError(ctx, e.Name); err != nil {
				return changed, err
			}
		}
	}
	return changed, nil
}

// load reads a file that changed and indexes it. It reports whether a job
// changed; a file that cannot be used is an *invalidFile error.
func (c *Catalog) load(ctx context.Context, name string, byName map[string]store.IndexedFile, owner map[int64]string) (bool, error) {
	b, err := os.ReadFile(c.Path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil // removed while reading: the next sync sees it
	}
	if err != nil {
		return false, invalid("%w", err)
	}
	f, err := c.fileOf(name, b)
	if err != nil {
		return false, err
	}
	if ix, ok := byName[name]; ok && ix.Hash == f.Hash {
		if _, taken := owner[ix.ID]; !taken {
			owner[ix.ID] = name
			return false, c.store.TouchJobFile(ctx, ix.ID, f) // touched, not changed
		}
	}

	if !ValidName(name) {
		return false, invalid("file name %q: a job name uses a-z, 0-9, _ and -, up to 64 characters, starting with a letter or digit", name+Ext)
	}
	j, err := decode(name, b)
	if err != nil {
		return false, invalid("%w", err)
	}
	if err := Validate(j); err != nil {
		return false, invalid("%w", err)
	}
	if groups, err := c.store.ListGroups(ctx); err != nil {
		return false, err
	} else if err := CheckBlackouts(j, store.GroupMap(groups), c.now()); err != nil {
		return false, invalid("%w", err)
	}
	if j.ID < 0 {
		return false, invalid("id %d: leave it out, and acron gives the job one", j.ID)
	}
	if other, ok := owner[j.ID]; ok && j.ID != 0 && other != name {
		c.log.Info("job file has the ID of another; giving it a new one", "file", c.Path(name), "id", j.ID, "other", other)
		j.ID = 0
	}

	// The state of the job, and whether its next run is to be computed:
	//   - new to this machine (no ID, or an ID without a state): it runs on
	//     schedule from now;
	//   - indexed (maybe under another name): it keeps its state, and runs
	//     from now when its schedule changed;
	//   - with a state but not indexed (its file came back): it keeps its
	//     state, and gets a next run if it runs on schedule without one.
	var (
		prev *store.Job
		st   store.JobState
	)
	if j.ID != 0 {
		var err error
		if prev, err = c.store.GetJob(ctx, j.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		if st, err = c.store.GetJobState(ctx, j.ID); err != nil {
			return false, err
		}
	}
	exists := st.Exists
	enabled, next := st.Enabled, st.NextRunAt
	var reschedule bool
	switch {
	case !exists:
		enabled, reschedule = true, true
	case prev != nil:
		reschedule = !prev.Schedule.Equal(j.Schedule) || prev.Spread != j.Spread
	default:
		reschedule = next == nil
	}
	switch {
	case reschedule && enabled && j.Schedule.IsWithin():
		next = nil // the scheduler plans it from the runs of the job
	case reschedule && enabled:
		n, err := j.Next(c.now())
		if err != nil {
			return false, invalid("%w", err)
		}
		if n == nil {
			return false, invalid("the time of the once schedule, %s, has passed", j.Schedule.At[0])
		}
		next = n
	}

	switch {
	case j.ID == 0:
		id, err := c.store.NewJobID(ctx)
		if err != nil {
			return false, err
		}
		if b, err = setID(b, id); err != nil {
			return false, invalid("%w", err)
		}
		if f, err = c.write(name, b); err != nil {
			return false, err
		}
		j.ID = id
	case !exists:
		if err := c.store.EnsureJobState(ctx, j.ID); err != nil {
			return false, err
		}
	}
	owner[j.ID] = name
	if err := c.store.IndexJob(ctx, j, f); err != nil {
		return false, err
	}
	if reschedule {
		if err := c.store.SetJobState(ctx, j.ID, enabled, next); err != nil {
			return false, err
		}
	}
	if prev == nil {
		c.log.Info("job file read", "job", name, "id", j.ID)
	} else {
		c.log.Info("job file changed", "job", name, "id", j.ID)
	}
	return true, nil
}

// fileOf describes the content b of the file of a job as it is on disk.
func (c *Catalog) fileOf(name string, b []byte) (store.File, error) {
	info, err := os.Stat(c.Path(name))
	if err != nil {
		return store.File{}, err
	}
	sum := sha256.Sum256(b)
	return store.File{
		Path:    name + Ext,
		Hash:    hex.EncodeToString(sum[:]),
		Size:    info.Size(),
		ModTime: info.ModTime().UnixNano(),
	}, nil
}

// write replaces the file of a job with b at once: a reader sees the old
// content or the new one, never a part.
func (c *Catalog) write(name string, b []byte) (store.File, error) {
	if err := writeFile(c.Path(name), b); err != nil {
		return store.File{}, err
	}
	return c.fileOf(name, b)
}

// writeFile replaces a file with b at once.
func writeFile(path string, b []byte) error {
	dir, base := filepath.Split(path)
	tmp, err := os.CreateTemp(dir, "."+strings.TrimSuffix(base, Ext)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Create writes the file of a new, validated job and indexes it with its
// state (Enabled, NextRunAt). It fills in the ID and the times.
func (c *Catalog) Create(ctx context.Context, j *store.Job) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := os.Lstat(c.Path(j.Name)); err == nil {
		return ErrExists
	}
	if _, err := c.store.GetJobByName(ctx, j.Name); err == nil {
		return ErrExists
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	id, err := c.store.NewJobID(ctx)
	if err != nil {
		return err
	}
	j.ID = id
	b, err := encode(j, nil)
	if err == nil {
		var f store.File
		if f, err = c.write(j.Name, b); err == nil {
			err = c.store.IndexJob(ctx, j, f)
		}
	}
	if err == nil {
		err = c.store.SetJobState(ctx, id, j.Enabled, j.NextRunAt)
	}
	if err != nil {
		os.Remove(c.Path(j.Name))
		c.store.DeleteJob(ctx, id)
		return err
	}
	return c.reload(ctx, j)
}

// Update writes the definition of a validated job to its file and the index.
// It does not change the state; the caller saves that with SetJobState. It
// returns ErrChanged when the file changed on disk since it was indexed, and
// reads the file again. Given the version (FileHash) the caller read, it
// returns ErrStale when the job changed since.
func (c *Catalog) Update(ctx context.Context, j *store.Job, version string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	ix, err := c.store.IndexedFileOf(ctx, j.ID)
	if err != nil {
		return err
	}
	if version != "" && version != ix.Hash {
		return ErrStale
	}
	old, err := os.ReadFile(c.Path(j.Name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if sum := sha256.Sum256(old); err != nil || hex.EncodeToString(sum[:]) != ix.Hash {
		if _, err := c.sync(ctx); err != nil {
			c.log.Error("read job files", "err", err)
		}
		return ErrChanged
	}
	b, err := encode(j, old)
	if err != nil {
		return err
	}
	f, err := c.write(j.Name, b)
	if err != nil {
		return err
	}
	if err := c.store.IndexJob(ctx, j, f); err != nil {
		return err
	}
	return c.store.ClearFileError(ctx, j.Name)
}

// Delete removes the file of a job, and the job with its state and runs.
func (c *Catalog) Delete(ctx context.Context, j *store.Job) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.Remove(c.Path(j.Name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := c.store.ClearFileError(ctx, j.Name); err != nil {
		return err
	}
	return c.store.DeleteJob(ctx, j.ID)
}

func (c *Catalog) reload(ctx context.Context, j *store.Job) error {
	got, err := c.store.GetJob(ctx, j.ID)
	if err != nil {
		return err
	}
	*j = *got
	return nil
}

// MaxStopGrace is the longest stop_grace: the daemon waits for the runs it
// stops when it stops, and a service manager does not wait long.
const MaxStopGrace = time.Minute

// MaxHistory is the most runs a job may keep.
const MaxHistory = 10000

// normalizeNotifyOn checks the runs a job asks to be told of and puts them in
// the order of store.NotifyOn, once each; nil for none.
func normalizeNotifyOn(on []string) ([]string, error) {
	var out []string
	for _, e := range store.NotifyOn {
		if slices.Contains(on, e) {
			out = append(out, e)
		}
	}
	for _, e := range on {
		if !slices.Contains(store.NotifyOn, e) {
			return nil, fmt.Errorf("notify_on %q: give started (when a run starts) or finished (when it ends)", e)
		}
	}
	return out, nil
}

// MaxHistoryDays is the most days a job may keep its older runs for.
const MaxHistoryDays = 366

// Limits of retry.
const (
	maxRetryAttempts = 10
	minRetryBackoff  = 10 * time.Second
)

// validRetry checks the retry of a job and fills in its defaults.
func validRetry(j *store.Job) error {
	r := j.Retry
	if r == nil {
		return nil
	}
	if j.Schedule.IsWithin() {
		return errors.New("retry: a job of a within schedule runs a failure again by retry_after of its schedule")
	}
	if r.MaxAttempts == 0 {
		r.MaxAttempts = store.DefaultRetryAttempts
	}
	if r.MaxAttempts < 2 || r.MaxAttempts > maxRetryAttempts {
		return fmt.Errorf("retry.max_attempts %d: give the runs in all, the first one too, from 2 to %d", r.MaxAttempts, maxRetryAttempts)
	}
	if r.Backoff == 0 {
		r.Backoff = store.DefaultRetryBackoff
	}
	if r.Backoff < minRetryBackoff || r.Backoff > store.MaxBackoff || r.Backoff%time.Second != 0 {
		return fmt.Errorf("retry.backoff %s: give whole seconds from %s to %s", FormatDuration(r.Backoff), FormatDuration(minRetryBackoff), FormatDuration(store.MaxBackoff))
	}
	if len(r.On) == 0 {
		r.On = slices.Clone(store.DefaultRetryOn)
	}
	seen := map[string]bool{}
	var on []string
	for _, s := range []string{store.StatusFailed, store.StatusTimeout, store.StatusAborted} {
		if slices.Contains(r.On, s) {
			on, seen[s] = append(on, s), true
		}
	}
	for _, s := range r.On {
		if !seen[s] {
			return fmt.Errorf("retry.on %q: use failed, timeout or aborted (a denied run is not run again: allow the tool)", s)
		}
	}
	r.On = on
	return nil
}

// CheckBlackouts rejects a job whose windows, with those of its groups,
// leave it no time to start, or, on a within schedule, no time to run in
// time.
func CheckBlackouts(j *store.Job, groups map[string]*store.Group, now time.Time) error {
	bs, err := j.Blackouts(groups)
	if err != nil || len(bs) == 0 {
		return err
	}
	return bs.Check(j.Schedule, now)
}

// Limits of check.
const (
	maxCheckTimeout  = time.Hour
	maxItems         = 100
	maxItemAttempts  = 10
	maxDedupeTTLDays = 365
	minCheckTimeout  = time.Second
)

// validCheck checks the check of a job and fills in its defaults.
func validCheck(c *store.Check) error {
	if c == nil {
		return nil
	}
	if strings.TrimSpace(c.Command) == "" {
		return errors.New("check.command: give the command that writes the items to do, one a line")
	}
	switch c.Mode {
	case "":
		c.Mode = store.CheckBatch
	case store.CheckBatch, store.CheckPerItem:
	default:
		return fmt.Errorf("check.mode %q: use batch (one run of the job with all the items) or per_item (one for each item)", c.Mode)
	}
	if c.Timeout == 0 {
		c.Timeout = store.DefaultCheckTimeout
	}
	if c.Timeout < minCheckTimeout || c.Timeout > maxCheckTimeout || c.Timeout%time.Second != 0 {
		return fmt.Errorf("check.timeout %s: give whole seconds from 1s to 1h", FormatDuration(c.Timeout))
	}
	if c.DedupeTTL == 0 {
		c.DedupeTTL = store.DefaultDedupeTTL
	}
	if days := c.DedupeTTL / (24 * time.Hour); days < 1 || days > maxDedupeTTLDays || c.DedupeTTL%(24*time.Hour) != 0 {
		return fmt.Errorf("check.dedupe_ttl_days: give the days an item is kept as done, from 1 to %d", maxDedupeTTLDays)
	}
	if c.MaxItems == 0 {
		c.MaxItems = store.DefaultMaxItems
	}
	if c.MaxItems < 1 || c.MaxItems > maxItems {
		return fmt.Errorf("check.max_items %d: give the items a run takes, from 1 to %d", c.MaxItems, maxItems)
	}
	if c.MaxItemAttempts == 0 {
		c.MaxItemAttempts = store.DefaultMaxItemAttempts
	}
	if c.MaxItemAttempts < 1 || c.MaxItemAttempts > maxItemAttempts {
		return fmt.Errorf("check.max_item_attempts %d: give the failures after which an item is left out, from 1 to %d", c.MaxItemAttempts, maxItemAttempts)
	}
	return nil
}
