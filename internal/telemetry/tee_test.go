package telemetry

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestTee(t *testing.T) {
	var file, sent bytes.Buffer
	tee := NewTee(slog.NewTextHandler(&file, nil))
	log := slog.New(tee)
	job := log.With("job", "a") // made before the second handler is set
	job.Info("before")
	if file.Len() == 0 || !strings.Contains(file.String(), "before") {
		t.Fatalf("file:\n%s", file.String())
	}

	tee.Set(slog.NewTextHandler(&sent, &slog.HandlerOptions{Level: slog.LevelDebug}))
	job.WithGroup("g").Info("during", "k", "v")
	log.Debug("below the level")
	if got := sent.String(); !strings.Contains(got, "msg=during job=a g.k=v") || strings.Contains(got, "before") || strings.Contains(got, "below") {
		t.Errorf("sent:\n%s", got)
	}
	if !strings.Contains(file.String(), "msg=during job=a g.k=v") {
		t.Errorf("file:\n%s", file.String())
	}

	tee.Set(nil)
	n := sent.Len()
	job.Info("after")
	if sent.Len() != n || !strings.Contains(file.String(), "msg=after") {
		t.Errorf("after Set(nil): sent:\n%s\nfile:\n%s", sent.String(), file.String())
	}
}
