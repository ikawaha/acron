package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// A group is defined by a file in the groups directory, named after it:
//
//	# ~/.acron/groups/example-api.yaml
//	description: the API of example.com
//	max_concurrent: 1
//
// Groups have no state of their own, so the index of them is rebuilt from
// the files at each sync.

// groupFile is the content of a group file.
type groupFile struct {
	Description   string   `yaml:"description,omitempty"`
	MaxConcurrent int      `yaml:"max_concurrent"`
	MinGap        string   `yaml:"min_gap,omitempty"`
	Cooldown      string   `yaml:"cooldown,omitempty"`
	Queue         string   `yaml:"queue,omitempty"`
	StarveAfter   string   `yaml:"starve_after,omitempty"`
	Blackout      []string `yaml:"blackout,omitempty,flow"`
	Timezone      string   `yaml:"timezone,omitempty"`
}

// groupFileOf writes a group as its file does, leaving out the defaults.
func groupFileOf(g *store.Group) groupFile {
	f := groupFile{Description: g.Description, MaxConcurrent: g.MaxConcurrent, Blackout: g.Blackout, Timezone: g.Timezone}
	if g.MinGap > 0 {
		f.MinGap = FormatDuration(g.MinGap)
	}
	if g.Cooldown > 0 {
		f.Cooldown = FormatDuration(g.Cooldown)
	}
	if g.Queue != "" && g.Queue != store.QueueStrict {
		f.Queue = g.Queue
	}
	if g.StarveAfter != 0 && g.StarveAfter != store.DefaultStarveAfter {
		f.StarveAfter = FormatDuration(g.StarveAfter)
	}
	return f
}

// ValidGroup checks a group and fills in its defaults.
func ValidGroup(g *store.Group) error {
	if !ValidName(g.Name) {
		return fmt.Errorf("group name %q: use a-z, 0-9, _ and -, up to 64 characters, starting with a letter or digit", g.Name)
	}
	if g.MaxConcurrent < 1 {
		return fmt.Errorf("max_concurrent %d: give the number of slots of the group, 1 or more", g.MaxConcurrent)
	}
	for name, d := range map[string]time.Duration{"min_gap": g.MinGap, "cooldown": g.Cooldown} {
		if d < 0 || d > 24*time.Hour || d%time.Second != 0 {
			return fmt.Errorf("%s %s: give whole seconds up to 24h, such as 30s or 2m", name, d)
		}
	}
	switch g.Queue {
	case "":
		g.Queue = store.QueueStrict
	case store.QueueStrict, store.QueueBackfill:
	default:
		return fmt.Errorf("queue %q: use strict (no overtaking) or backfill (later runs take free slots)", g.Queue)
	}
	if g.StarveAfter == 0 {
		g.StarveAfter = store.DefaultStarveAfter
	}
	if g.StarveAfter < time.Minute || g.StarveAfter > 24*time.Hour || g.StarveAfter%time.Second != 0 {
		return fmt.Errorf("starve_after %s: give whole seconds from 1m to 24h", g.StarveAfter)
	}
	var err error
	if g.Blackout, err = schedule.NormalizeBlackout(g.Blackout); err != nil {
		return err
	}
	b, err := schedule.ParseBlackout(g.Blackout, g.Timezone)
	if err != nil {
		return err
	}
	if _, all := (schedule.Blackouts{b}).Longest(time.Now()); all && len(g.Blackout) > 0 {
		return errors.New("blackout: the windows cover all the time, so no run of the group would start")
	}
	return nil
}

// ParseDuration reads a duration of a file or of the API, such as 30s,
// 1m30s or 2h, naming the field in the error.
func ParseDuration(field, v string) (time.Duration, error) {
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s %q: write a duration such as 30s, 1m30s or 2h", field, v)
	}
	return d, nil
}

// FormatDuration writes a duration of whole seconds as 30s, 1m30s or 2h.
func FormatDuration(d time.Duration) string {
	h, m, s := int(d/time.Hour), int(d%time.Hour/time.Minute), int(d%time.Minute/time.Second)
	out := ""
	if h > 0 {
		out += fmt.Sprintf("%dh", h)
	}
	if m > 0 {
		out += fmt.Sprintf("%dm", m)
	}
	if s > 0 || out == "" {
		out += fmt.Sprintf("%ds", s)
	}
	return out
}

// Errors of the writes of groups.
var (
	// ErrInUse is returned by DeleteGroup when jobs are in the group.
	ErrInUse = errors.New("jobs are in the group")
	// ErrNoGroup is returned by UpdateGroup and DeleteGroup when no group has the name.
	ErrNoGroup = errors.New("no group has the name")
)

// groupErrorPrefix starts the name under which the error of a group file is
// recorded with the errors of the job files. Job names have no slash.
const groupErrorPrefix = "groups/"

func isGroupError(name string) bool { return strings.HasPrefix(name, groupErrorPrefix) }

// GroupPath returns the path of the file of a group.
func (c *Catalog) GroupPath(name string) string { return filepath.Join(c.groupsDir, name+Ext) }

// ErrorPath returns the path of the file of a file error, of a job or of a group.
func (c *Catalog) ErrorPath(name string) string {
	if g, ok := strings.CutPrefix(name, groupErrorPrefix); ok {
		return c.GroupPath(g)
	}
	return c.Path(name)
}

// decodeGroup reads a group file.
func decodeGroup(name string, b []byte) (*store.Group, error) {
	var f groupFile
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file is empty")
		}
		return nil, err
	}
	g := &store.Group{Name: name, Description: f.Description, MaxConcurrent: f.MaxConcurrent, Queue: f.Queue,
		Blackout: f.Blackout, Timezone: f.Timezone}
	var err error
	if g.MinGap, err = ParseDuration("min_gap", f.MinGap); err != nil {
		return nil, err
	}
	if g.Cooldown, err = ParseDuration("cooldown", f.Cooldown); err != nil {
		return nil, err
	}
	if g.StarveAfter, err = ParseDuration("starve_after", f.StarveAfter); err != nil {
		return nil, err
	}
	if err := ValidGroup(g); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	g.FileHash = hex.EncodeToString(sum[:])
	return g, nil
}

// syncGroups rebuilds the index of the groups from their files. A file that
// cannot be used is recorded as a file error, and its group keeps its last
// good definition. It reports whether a group changed.
func (c *Catalog) syncGroups(ctx context.Context) (bool, error) {
	entries, err := os.ReadDir(c.groupsDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	old, err := c.store.ListGroups(ctx)
	if err != nil {
		return false, err
	}
	prev := map[string]*store.Group{}
	for _, g := range old {
		prev[g.Name] = g
	}
	var groups []*store.Group
	ok := map[string]bool{}
	for _, e := range entries {
		name, isFile := jobName(e.Name())
		if !isFile || e.IsDir() {
			continue
		}
		g, err := c.loadGroup(name)
		if err != nil {
			c.log.Warn("group file not used", "file", c.GroupPath(name), "err", err)
			if err := c.store.SetFileError(ctx, groupErrorPrefix+name, err.Error()); err != nil {
				return false, err
			}
			if p, found := prev[name]; found {
				groups = append(groups, p) // keeps its last good definition
			}
			continue
		}
		ok[name] = true
		groups = append(groups, g)
	}

	changed := len(groups) != len(old)
	for _, g := range groups {
		if p, found := prev[g.Name]; !found || p.FileHash != g.FileHash {
			changed = true
		}
	}
	if changed {
		if err := c.store.ReplaceGroups(ctx, groups); err != nil {
			return false, err
		}
	}
	ferrs, err := c.store.FileErrors(ctx)
	if err != nil {
		return changed, err
	}
	for _, e := range ferrs {
		if g, isGroup := strings.CutPrefix(e.Name, groupErrorPrefix); isGroup && (ok[g] || !fileExists(c.GroupPath(g))) {
			if err := c.store.ClearFileError(ctx, e.Name); err != nil {
				return changed, err
			}
		}
	}
	return changed, nil
}

func (c *Catalog) loadGroup(name string) (*store.Group, error) {
	if !ValidName(name) {
		return nil, fmt.Errorf("file name %q: a group name uses a-z, 0-9, _ and -, up to 64 characters, starting with a letter or digit", name+Ext)
	}
	b, err := os.ReadFile(c.GroupPath(name))
	if err != nil {
		return nil, err
	}
	return decodeGroup(name, b)
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// CreateGroup writes the file of a new group and indexes it.
func (c *Catalog) CreateGroup(ctx context.Context, g *store.Group) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if fileExists(c.GroupPath(g.Name)) {
		return ErrExists
	}
	b, err := encodeValue(groupFileOf(g), nil, nil)
	if err != nil {
		return err
	}
	return c.writeGroup(ctx, g, b)
}

// UpdateGroup writes the definition of a group to its file, keeping the
// comments of the file. Given the version (FileHash) the caller read, it
// returns ErrStale when the group changed since; it returns ErrChanged when
// the file changed on disk and was not read yet.
func (c *Catalog) UpdateGroup(ctx context.Context, g *store.Group, version string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, err := c.store.GetGroup(ctx, g.Name)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNoGroup
	} else if err != nil {
		return err
	}
	if version != "" && version != cur.FileHash {
		return ErrStale
	}
	old, err := os.ReadFile(c.GroupPath(g.Name))
	if sum := sha256.Sum256(old); err != nil || hex.EncodeToString(sum[:]) != cur.FileHash {
		if _, err := c.sync(ctx); err != nil {
			c.log.Error("read job files", "err", err)
		}
		return ErrChanged
	}
	b, err := encodeValue(groupFileOf(g), old, nil)
	if err != nil {
		return err
	}
	return c.writeGroup(ctx, g, b)
}

func (c *Catalog) writeGroup(ctx context.Context, g *store.Group, b []byte) error {
	if err := os.MkdirAll(c.groupsDir, 0o700); err != nil {
		return err
	}
	if err := writeFile(c.GroupPath(g.Name), b); err != nil {
		return err
	}
	if _, err := c.syncGroups(ctx); err != nil {
		return err
	}
	got, err := c.store.GetGroup(ctx, g.Name)
	if err != nil {
		return err
	}
	*g = *got
	c.changed()
	return nil
}

// DeleteGroup removes the file of a group that no job is in.
func (c *Catalog) DeleteGroup(ctx context.Context, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.store.GetGroup(ctx, name); errors.Is(err, store.ErrNotFound) {
		return ErrNoGroup
	} else if err != nil {
		return err
	}
	jobs, err := c.store.JobsInGroup(ctx, name)
	if err != nil {
		return err
	}
	if len(jobs) > 0 {
		return fmt.Errorf("%w: %s", ErrInUse, strings.Join(jobs, ", "))
	}
	if err := os.Remove(c.GroupPath(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := c.syncGroups(ctx); err != nil {
		return err
	}
	c.changed()
	return nil
}

// changed tells of a change made by a write, as Sync does of the changes it reads.
func (c *Catalog) changed() {
	if c.onChange != nil {
		go c.onChange()
	}
}
