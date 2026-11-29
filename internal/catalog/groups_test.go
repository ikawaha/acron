package catalog

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

func putGroup(t *testing.T, c *Catalog, name, content string) {
	t.Helper()
	if err := os.MkdirAll(c.groupsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.GroupPath(name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSyncGroups(t *testing.T) {
	ctx := context.Background()
	c, st := newTestCatalog(t)
	putGroup(t, c, "api", "# example.com\ndescription: the API\nmax_concurrent: 2\n")
	putGroup(t, c, "local", "max_concurrent: 4\n")
	mustSync(t, c)
	gs, err := st.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 2 || gs[0].Name != "api" || gs[0].MaxConcurrent != 2 || gs[0].Description != "the API" || gs[0].FileHash == "" {
		t.Fatalf("groups = %+v", gs)
	}

	// A broken file keeps its last good definition, and is reported.
	putGroup(t, c, "api", "max_concurrent: 0\n")
	putGroup(t, c, "typo", "max_concurent: 1\n")
	mustSync(t, c)
	if g, err := st.GetGroup(ctx, "api"); err != nil || g.MaxConcurrent != 2 {
		t.Errorf("api after a broken file = %+v, %v", g, err)
	}
	if _, err := st.GetGroup(ctx, "typo"); err == nil {
		t.Error("a group from a broken file was indexed")
	}
	if e := fileError(t, st, "groups/api"); !strings.Contains(e, "max_concurrent 0") {
		t.Errorf("error of api = %q", e)
	}
	if e := fileError(t, st, "groups/typo"); !strings.Contains(e, "max_concurent") {
		t.Errorf("error of typo = %q", e)
	}
	if p := c.ErrorPath("groups/api"); p != c.GroupPath("api") {
		t.Errorf("path of the error = %s", p)
	}

	// Fixed, removed: the errors go.
	putGroup(t, c, "api", "max_concurrent: 3\n")
	os.Remove(c.GroupPath("typo"))
	os.Remove(c.GroupPath("local"))
	mustSync(t, c)
	gs, _ = st.ListGroups(ctx)
	if len(gs) != 1 || gs[0].MaxConcurrent != 3 {
		t.Errorf("groups = %+v", gs)
	}
	if fileError(t, st, "groups/api") != "" || fileError(t, st, "groups/typo") != "" {
		t.Error("errors stay after the fix")
	}
}

func TestJobGroups(t *testing.T) {
	c, st := newTestCatalog(t)
	put(t, c, "weather", spec(t, "0 13 * * *")+"groups: [api, local]\nweight: 2\n")
	mustSync(t, c)
	j := job(t, st, "weather")
	if len(j.Groups) != 2 || j.Groups[0] != "api" || j.Weight != 2 {
		t.Errorf("groups %v, weight %d", j.Groups, j.Weight)
	}
	for _, tc := range []struct{ extra, want string }{
		{"weight: -1\n", "weight -1"},
		{"groups: [API]\n", "group \"API\""},
		{"groups: [api, api]\n", "twice"},
	} {
		put(t, c, "bad", spec(t, "0 13 * * *")+tc.extra)
		mustSync(t, c)
		if e := fileError(t, st, "bad"); !strings.Contains(e, tc.want) {
			t.Errorf("%q: error = %q, want one about %q", tc.extra, e, tc.want)
		}
	}
	// A weight of 1 is left out of a file the API writes.
	j.Weight = 1
	b, err := encode(j, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); strings.Contains(s, "weight") || !strings.Contains(s, "groups: [api, local]\n") {
		t.Errorf("file:\n%s", s)
	}
}

func TestGroupWrites(t *testing.T) {
	ctx := context.Background()
	c, st := newTestCatalog(t)
	g := &storeGroup{Name: "api", Description: "the API", MaxConcurrent: 1}
	if err := c.CreateGroup(ctx, g.store()); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateGroup(ctx, g.store()); !errors.Is(err, ErrExists) {
		t.Errorf("second create: err = %v", err)
	}
	created, _ := st.GetGroup(ctx, "api")

	// An update keeps the comments of the file.
	b, _ := os.ReadFile(c.GroupPath("api"))
	putGroup(t, c, "api", "# shared with the batch jobs\n"+string(b))
	mustSync(t, c)
	cur, _ := st.GetGroup(ctx, "api")
	if err := c.UpdateGroup(ctx, g.with(2).store(), created.FileHash); !errors.Is(err, ErrStale) {
		t.Errorf("update of an old version: err = %v", err)
	}
	if err := c.UpdateGroup(ctx, g.with(2).store(), cur.FileHash); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(c.GroupPath("api"))
	if s := string(b); !strings.HasPrefix(s, "# shared with the batch jobs\n") || !strings.Contains(s, "max_concurrent: 2\n") {
		t.Errorf("file:\n%s", s)
	}
	if err := c.UpdateGroup(ctx, (&storeGroup{Name: "nope", MaxConcurrent: 1}).store(), ""); !errors.Is(err, ErrNoGroup) {
		t.Errorf("update of no group: err = %v", err)
	}

	// A group with jobs cannot be deleted.
	put(t, c, "weather", spec(t, "0 13 * * *")+"groups: [api]\n")
	mustSync(t, c)
	if err := c.DeleteGroup(ctx, "api"); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "weather") {
		t.Errorf("delete in use: err = %v", err)
	}
	os.Remove(c.Path("weather"))
	mustSync(t, c)
	if err := c.DeleteGroup(ctx, "api"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.GroupPath("api")); !os.IsNotExist(err) {
		t.Error("the file stays")
	}
}

// storeGroup builds groups for the tests.
type storeGroup struct {
	Name, Description string
	MaxConcurrent     int
}

func (g storeGroup) with(n int) storeGroup { g.MaxConcurrent = n; return g }

func (g storeGroup) store() *store.Group {
	return &store.Group{Name: g.Name, Description: g.Description, MaxConcurrent: g.MaxConcurrent}
}

func TestJobTags(t *testing.T) {
	c, st := newTestCatalog(t)
	put(t, c, "weather", spec(t, "0 13 * * *")+"tags: [天気, daily]\n")
	mustSync(t, c)
	if j := job(t, st, "weather"); len(j.Tags) != 2 || j.Tags[0] != "天気" {
		t.Errorf("tags = %v", j.Tags)
	}
	for _, tc := range []struct{ extra, want string }{
		{"tags: [\"a b\"]\n", "without spaces"},
		{"tags: [\"a,b\"]\n", "without spaces"},
		{"tags: [\"\"]\n", "1 to 64"},
		{"tags: [" + strings.Repeat("あ", 65) + "]\n", "1 to 64"},
		{"tags: [x, x]\n", "twice"},
	} {
		put(t, c, "bad", spec(t, "0 13 * * *")+tc.extra)
		mustSync(t, c)
		if e := fileError(t, st, "bad"); !strings.Contains(e, tc.want) {
			t.Errorf("%q: error = %q, want one about %q", tc.extra, e, tc.want)
		}
	}
	j := job(t, st, "weather")
	b, err := encode(j, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "tags: [天気, daily]\n") {
		t.Errorf("file:\n%s", b)
	}
}

func TestGroupTiming(t *testing.T) {
	ctx := context.Background()
	c, st := newTestCatalog(t)
	putGroup(t, c, "api", "max_concurrent: 2\nmin_gap: 30s\ncooldown: 1m30s\nqueue: backfill\nstarve_after: 10m\n")
	mustSync(t, c)
	g, err := st.GetGroup(ctx, "api")
	if err != nil {
		t.Fatal(err)
	}
	if g.MinGap != 30*time.Second || g.Cooldown != 90*time.Second || g.Queue != store.QueueBackfill || g.StarveAfter != 10*time.Minute {
		t.Errorf("group = %+v", g)
	}
	putGroup(t, c, "plain", "max_concurrent: 1\n")
	mustSync(t, c)
	if g, _ := st.GetGroup(ctx, "plain"); g.Queue != store.QueueStrict || g.StarveAfter != store.DefaultStarveAfter {
		t.Errorf("defaults = %+v", g)
	}
	for _, tc := range []struct{ content, want string }{
		{"max_concurrent: 1\nmin_gap: soon\n", "min_gap"},
		{"max_concurrent: 1\ncooldown: 25h\n", "cooldown"},
		{"max_concurrent: 1\nqueue: fifo\n", "queue"},
		{"max_concurrent: 1\nstarve_after: 10s\n", "starve_after"},
	} {
		putGroup(t, c, "bad", tc.content)
		mustSync(t, c)
		if e := fileError(t, st, "groups/bad"); !strings.Contains(e, tc.want) {
			t.Errorf("%q: error = %q, want one about %s", tc.content, e, tc.want)
		}
	}
	// The API writes only what is not the default.
	b, err := encodeValue(groupFileOf(g), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); s != "max_concurrent: 2\nmin_gap: 30s\ncooldown: 1m30s\nqueue: backfill\nstarve_after: 10m\n" {
		t.Errorf("file:\n%s", s)
	}

	// max_wait of a job.
	put(t, c, "weather", spec(t, "0 13 * * *")+"max_wait: 20m\n")
	mustSync(t, c)
	if j := job(t, st, "weather"); j.MaxWait != 20*time.Minute {
		t.Errorf("max_wait = %v", j.MaxWait)
	}
	put(t, c, "bad-wait", spec(t, "0 13 * * *")+"max_wait: 10s\n")
	mustSync(t, c)
	if e := fileError(t, st, "bad-wait"); !strings.Contains(e, "max_wait") {
		t.Errorf("error = %q", e)
	}
}
