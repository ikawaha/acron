package service

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/catalog"
)

// TestSpecOf creates a job from a file, as acron create -f does, and reads
// the file the daemon wrote: it is the same job.
func TestSpecOf(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t, time.Now())
	dir := t.TempDir()
	in := `description: reviews the PRs
kind: prompt
tags: [review, gh]
schedule: weekdays 09:00,13:00
groups: [gh]
weight: 2
max_wait: 20m
interruptible: true
stop_grace: 30s
spread: 15m
history: 40
history_days: 14
catch_up: skip
timeout: 1h30m
workdir: ` + dir + `
model: sonnet
permission_mode: acceptEdits
allowed_tools: [Read, "Bash(gh pr view:*)"]
disallowed_tools: [Edit]
tools: []
sandbox:
  read: [~/.gitconfig]
  network: [api.github.com]
  allow_bash: true
notify_on: [started, finished]
retry: {max_attempts: 2, backoff: 2m}
blackout: ["12:00-13:00"]
check:
  command: gh pr list
  max_items: 3
prompt: |
  Review the PRs.
`
	want, err := catalog.Decode("review", []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, SpecOf(want, true)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.catalog.Path("review"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := catalog.Decode("review", b)
	if err != nil {
		t.Fatal(err)
	}
	got.ID, want.ScheduleSource = 0, ""
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the job created =\n%+v\nwant\n%+v\nfile:\n%s", got, want, b)
	}
	j := mustJob(t, s.store, "review")
	if j.Enabled {
		t.Errorf("the job is not paused")
	}
}
