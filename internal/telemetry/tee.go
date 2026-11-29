package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
)

// Tee is a slog handler that writes to a handler of its own (the file of
// the log) and also to a second one that may be set later (LogHandler,
// once the telemetry starts) and taken away (before it stops): the logger
// of the daemon is made before the configuration that tells whether to
// send its records is read. The loggers made from it with With and
// WithGroup follow the second handler too.
type Tee struct {
	main  slog.Handler
	extra *atomic.Pointer[slog.Handler] // shared by all made from the same NewTee
	ops   []func(slog.Handler) slog.Handler
}

// NewTee writes to main, and to nothing else until Set.
func NewTee(main slog.Handler) *Tee {
	return &Tee{main: main, extra: new(atomic.Pointer[slog.Handler])}
}

// Set sets the second handler; nil takes it away.
func (t *Tee) Set(h slog.Handler) {
	if h == nil {
		t.extra.Store(nil)
		return
	}
	t.extra.Store(&h)
}

// second is the second handler, with the attributes and groups of t.
func (t *Tee) second() slog.Handler {
	p := t.extra.Load()
	if p == nil {
		return nil
	}
	h := *p
	for _, op := range t.ops {
		h = op(h)
	}
	return h
}

// Enabled follows the main handler: the second gets the records of the
// levels written to the file, and no others.
func (t *Tee) Enabled(ctx context.Context, l slog.Level) bool { return t.main.Enabled(ctx, l) }

func (t *Tee) Handle(ctx context.Context, r slog.Record) error {
	err := t.main.Handle(ctx, r.Clone())
	if h := t.second(); h != nil && h.Enabled(ctx, r.Level) {
		err = errors.Join(err, h.Handle(ctx, r))
	}
	return err
}

func (t *Tee) with(main slog.Handler, op func(slog.Handler) slog.Handler) *Tee {
	ops := append(t.ops[:len(t.ops):len(t.ops)], op)
	return &Tee{main: main, extra: t.extra, ops: ops}
}

func (t *Tee) WithAttrs(as []slog.Attr) slog.Handler {
	return t.with(t.main.WithAttrs(as), func(h slog.Handler) slog.Handler { return h.WithAttrs(as) })
}

func (t *Tee) WithGroup(name string) slog.Handler {
	return t.with(t.main.WithGroup(name), func(h slog.Handler) slog.Handler { return h.WithGroup(name) })
}
