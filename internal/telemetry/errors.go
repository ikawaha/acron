package telemetry

import (
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
)

// errorEvery is how often an error of OTel that keeps coming is written.
const errorEvery = 10 * time.Minute

// LogErrors makes OTel write its errors, such as those of sending to a
// receiver that does not run, to h, the file of the log of the daemon, as
// warnings, the same error once in errorEvery. Without it, OTel writes them
// with log.Print, which goes to the default of slog, the Tee: the error of
// sending the records of the log became a record to send, which failed
// again a second later, and so on, every second while the receiver was down.
func LogErrors(h slog.Handler) {
	otel.SetErrorHandler(newErrorLog(h, errorEvery, time.Now))
}

// errorLog is the handler of the errors of OTel of LogErrors.
type errorLog struct {
	log   *slog.Logger
	every time.Duration
	now   func() time.Time

	mu   sync.Mutex
	seen map[string]*seenError // by the text of the error
}

// seenError is an error that errorLog wrote, and the same ones it left out.
type seenError struct {
	at      time.Time // when it was written
	leftOut int       // how many came after it and were not written
}

func newErrorLog(h slog.Handler, every time.Duration, now func() time.Time) *errorLog {
	return &errorLog{log: slog.New(h), every: every, now: now, seen: map[string]*seenError{}}
}

// Handle writes err, unless it wrote the same within every; then it counts
// it, to tell how many it left out when it writes it next.
func (e *errorLog) Handle(err error) {
	if err == nil {
		return
	}
	text, now := err.Error(), e.now()
	e.mu.Lock()
	s := e.seen[text]
	if s != nil && now.Sub(s.at) < e.every {
		s.leftOut++
		e.mu.Unlock()
		return
	}
	if s == nil {
		// Forget the errors that did not come again within every, so that
		// errors with changing texts do not pile up.
		for k, old := range e.seen {
			if now.Sub(old.at) >= e.every {
				delete(e.seen, k)
			}
		}
		s = &seenError{}
		e.seen[text] = s
	}
	leftOut := s.leftOut
	s.at, s.leftOut = now, 0
	e.mu.Unlock()
	if leftOut > 0 {
		e.log.Warn("telemetry", "err", text, "left_out", leftOut)
		return
	}
	e.log.Warn("telemetry", "err", text)
}
