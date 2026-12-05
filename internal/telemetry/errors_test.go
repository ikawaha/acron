package telemetry

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
)

// The same error is written once in every, with how many were left out.
func TestErrorLog(t *testing.T) {
	var buf bytes.Buffer
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	e := newErrorLog(slog.NewTextHandler(&buf, nil), 10*time.Minute, func() time.Time { return now })
	refused := errors.New(`Post "http://localhost:4318/v1/logs": connection refused`)
	lines := func() []string { return strings.Split(strings.TrimSpace(buf.String()), "\n") }

	for range 3 {
		e.Handle(refused)
	}
	e.Handle(errors.New("another"))
	e.Handle(nil)
	if got := lines(); len(got) != 2 || !strings.Contains(got[0], `level=WARN msg=telemetry err="Post \"http://localhost:4318/v1/logs\": connection refused"`) || strings.Contains(got[0], "left_out") || !strings.Contains(got[1], "err=another") {
		t.Fatalf("within 10m:\n%s", buf.String())
	}

	now = now.Add(9 * time.Minute)
	e.Handle(refused)
	if got := lines(); len(got) != 2 {
		t.Fatalf("after 9m:\n%s", buf.String())
	}
	now = now.Add(time.Minute)
	e.Handle(refused)
	if got := lines(); len(got) != 3 || !strings.Contains(got[2], "connection refused") || !strings.HasSuffix(got[2], "left_out=3") {
		t.Fatalf("after 10m:\n%s", buf.String())
	}
	// "another" did not come again in 10 minutes, and is forgotten when a
	// new error comes.
	e.Handle(errors.New("a third"))
	if _, ok := e.seen["another"]; ok || len(e.seen) != 2 {
		t.Errorf("seen: %v", e.seen)
	}
}

// The errors of OTel go to the handler of LogErrors, not to the default of
// slog: with the Tee there, they would be sent over OTLP too, and an error of
// sending the records of the log would be a record to send again.
func TestLogErrors(t *testing.T) {
	var file, sent bytes.Buffer
	tee := NewTee(slog.NewTextHandler(&file, nil))
	tee.Set(slog.NewTextHandler(&sent, nil))
	old := slog.Default()
	slog.SetDefault(slog.New(tee))
	t.Cleanup(func() { slog.SetDefault(old) })

	LogErrors(slog.NewTextHandler(&file, nil))
	otel.Handle(errors.New("could not send"))
	if !strings.Contains(file.String(), `level=WARN msg=telemetry err="could not send"`) || sent.Len() != 0 {
		t.Errorf("file:\n%s\nsent:\n%s", file.String(), sent.String())
	}
}
