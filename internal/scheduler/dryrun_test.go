package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

func TestDryRun(t *testing.T) {
	s, st, now := newQueueScheduler(t)
	ctx := context.Background()
	j := checkJob(t, st, &store.Check{Dedupe: true, DedupeTTL: time.Hour, MaxItems: 2, MaxItemAttempts: 1})
	// The check tells whether it is a dry run.
	j.Check.Command = `echo "dry=$ACRON_DRY_RUN" >&2; cat items`
	if err := st.IndexJob(ctx, j, store.File{Path: "c.yaml"}); err != nil {
		t.Fatal(err)
	}
	write(t, j.Workdir, "items", "done\nnew1\tone\ndead\nnew2\nnew3\n")
	if err := st.MarkItems(ctx, j.ID, 1, []string{"done"}, true, 1); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkItems(ctx, j.ID, 1, []string{"dead"}, false, 1); err != nil {
		t.Fatal(err)
	}

	d, err := s.DryRun(ctx, j)
	if err != nil {
		t.Fatal(err)
	}
	if d.Wait.Kind != "" || !d.WouldRun || d.Check == nil || !strings.Contains(d.Check.Log, "dry=1") {
		t.Fatalf("dry run: %+v, check %+v", d, d.Check)
	}
	var got []string
	for _, it := range d.Check.Items {
		got = append(got, it.Key+":"+it.Status)
	}
	if want := []string{"done:done", "new1:new", "dead:dead", "new2:new", "new3:later"}; !slices.Equal(got, want) {
		t.Errorf("items %v, want %v", got, want)
	}
	if d.Stdin != "new1\tone\nnew2\n" || !slices.Contains(d.Env, "ACRON_ITEMS=2") || d.Args[0] != "/bin/sh" {
		t.Errorf("stdin %q, env %v, args %q", d.Stdin, d.Env, d.Args)
	}
	// Nothing was run, recorded or marked.
	if rs := runs(t, st, j.ID); len(rs) != 0 {
		t.Errorf("runs: %+v", rs)
	}
	if _, err := os.Stat(filepath.Join(j.Workdir, "got")); err == nil {
		t.Error("the job ran")
	}
	if seen, _ := st.SeenItems(ctx, j.ID); len(seen) != 2 {
		t.Errorf("seen: %+v", seen)
	}

	// Nothing new: the job would not run.
	write(t, j.Workdir, "items", "done\n")
	if d, _ := s.DryRun(ctx, j); d.WouldRun || d.Stdin != "" {
		t.Errorf("nothing new: %+v", d)
	}
	// A failing check.
	write(t, j.Workdir, "items", "")
	os.Remove(filepath.Join(j.Workdir, "items"))
	if d, _ := s.DryRun(ctx, j); d.WouldRun || d.Check.Error == "" {
		t.Errorf("failing check: %+v", d.Check)
	}

	// A blackout window now: it would wait.
	w, end := window(now)
	j.Blackout, j.Check = []string{w}, nil
	if err := st.IndexJob(ctx, j, store.File{Path: "c.yaml"}); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.DryRun(ctx, j); d.Wait.Kind != WaitBlackout || !d.Wait.Until.Equal(end) || !d.WouldRun {
		t.Errorf("in a window: %+v", d)
	}
}

func TestDryRunPrompt(t *testing.T) {
	s, st, _ := newQueueScheduler(t)
	s.runner.(*Runner).ClaudeBin = "/bin/echo" // found; it never runs
	j := &store.Job{Name: "p", Schedule: schedule.MustParse("0 0 1 1 *"), Kind: store.KindPrompt, Prompt: "Hello.",
		AllowedTools: []string{"Read"}, Model: "sonnet", Workdir: t.TempDir(), TimeoutSec: 600, CatchUp: store.CatchUpOnce, Enabled: true, Weight: 1}
	addJob(t, st, j)
	d, err := s.DryRun(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	if d.Stdin != "Hello." || !slices.Contains(d.Args, "--allowedTools") || !slices.Contains(d.Args, "sonnet") || d.Timeout != 10*time.Minute {
		t.Errorf("dry run: %+v", d)
	}
}

func TestDryRunPerItem(t *testing.T) {
	s, st, _ := newQueueScheduler(t)
	j := checkJob(t, st, &store.Check{Dedupe: true, DedupeTTL: time.Hour, MaxItems: 10, MaxItemAttempts: 3, Mode: store.CheckPerItem})
	write(t, j.Workdir, "items", "a\nb\nc\n")
	d, err := s.DryRun(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	if d.Processes != 3 || d.Stdin != "a\n" || !slices.Contains(d.Env, "ACRON_ITEM_KEY=a") || !slices.Contains(d.Env, "ACRON_ITEMS=1") {
		t.Errorf("dry run: %+v", d)
	}
}
