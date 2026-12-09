package main

import (
	"strings"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
)

func TestSecText(t *testing.T) {
	for n, want := range map[int]string{0: "0s", 45: "45s", 60: "1m", 150: "2m30s", 3900: "1h5m"} {
		if got := secText(n); got != want {
			t.Errorf("secText(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestRunningNote(t *testing.T) {
	now := time.Now()
	du := &genjobs.UsualDuration{MedianSeconds: 120, P90Seconds: 180, Runs: 10}
	start := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
	for ago, want := range map[time.Duration]string{
		30 * time.Second:  "about 1m30s left",
		150 * time.Second: "(usually 2m)",
		200 * time.Second: "(longer than usual",
		500 * time.Second: "much longer than usual", // past max(360s, 480s)
	} {
		if got := runningNote(start(ago), du, now); !strings.Contains(got, want) {
			t.Errorf("after %s: %q, want %q in it", ago, got, want)
		}
	}
	// A tentative estimate tells what is left, but not "longer than usual".
	tentative := &genjobs.UsualDuration{MedianSeconds: 120, P90Seconds: 180, Runs: 3, Tentative: true}
	if got := runningNote(start(30*time.Second), tentative, now); !strings.Contains(got, "about 1m30s left") {
		t.Errorf("tentative, after 30s: %q", got)
	}
	if got := runningNote(start(200*time.Second), tentative, now); strings.Contains(got, "longer") || !strings.Contains(got, "usually 2m") {
		t.Errorf("tentative, after 200s: %q", got)
	}
	if got := runningNote(start(time.Minute), nil, now); got != "" {
		t.Errorf("without an estimate: %q", got)
	}
}
