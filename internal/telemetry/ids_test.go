package telemetry

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/ikawaha/acron/internal/store"
)

// records keeps the log records emitted.
type records struct {
	mu   sync.Mutex
	list []sdklog.Record
}

func (p *records) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }
func (p *records) OnEmit(_ context.Context, r *sdklog.Record) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.list = append(p.list, r.Clone())
	return nil
}
func (p *records) Shutdown(context.Context) error   { return nil }
func (p *records) ForceFlush(context.Context) error { return nil }

// The records of the log written with RunContext carry the trace that
// RunFinished sends for the run, and point at its root span.
func TestRunContext(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	ids := newIDGenerator(nil)
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans), sdktrace.WithIDGenerator(ids))
	tel, err := newTelemetry(tp, sdkmetric.NewMeterProvider(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tel.ids = ids
	logs := &records{}
	log := slog.New(otelslog.NewHandler(scope, otelslog.WithLoggerProvider(sdklog.NewLoggerProvider(sdklog.WithProcessor(logs)))))

	ctx := tel.RunContext(context.Background(), 7)
	log.InfoContext(ctx, "job started", "run", 7)
	log.InfoContext(tel.RunContext(context.Background(), 8), "job started", "run", 8)
	log.Info("no run")
	end := time.Now()
	tel.RunFinished(&store.Job{Name: "a"}, &store.Run{ID: 7, Status: store.StatusSuccess, StartedAt: end.Add(-time.Minute), FinishedAt: &end})

	var root sdktrace.ReadOnlySpan
	for _, s := range spans.GetSpans().Snapshots() {
		if s.Name() == SpanRun {
			root = s
		}
	}
	if root == nil {
		t.Fatal("no span of the run")
	}
	for _, s := range spans.GetSpans().Snapshots() {
		if s.SpanContext().TraceID() != root.SpanContext().TraceID() {
			t.Errorf("span %s is in trace %s, not %s", s.Name(), s.SpanContext().TraceID(), root.SpanContext().TraceID())
		}
	}
	if root.Parent().IsValid() {
		t.Errorf("the root span has a parent %v", root.Parent())
	}
	if len(logs.list) != 3 {
		t.Fatalf("%d records", len(logs.list))
	}
	if r := logs.list[0]; r.TraceID() != root.SpanContext().TraceID() || r.SpanID() != root.SpanContext().SpanID() {
		t.Errorf("the record of run 7 has trace %s span %s; the run has %s %s", r.TraceID(), r.SpanID(), root.SpanContext().TraceID(), root.SpanContext().SpanID())
	}
	if r := logs.list[1]; r.TraceID() == root.SpanContext().TraceID() || !r.TraceID().IsValid() {
		t.Errorf("the record of run 8 has trace %s", r.TraceID())
	}
	if r := logs.list[2]; r.TraceID().IsValid() {
		t.Errorf("a record of no run has trace %s", r.TraceID())
	}
	// Another daemon gives the same run another trace.
	if a, _ := newIDGenerator(nil).run(7); a == root.SpanContext().TraceID() {
		t.Error("two daemons give run 7 the same trace")
	}
	// Without telemetry, the context is as it was.
	var none *Telemetry
	if c := none.RunContext(context.Background(), 7); trace.SpanContextFromContext(c).IsValid() {
		t.Error("a nil Telemetry put a trace in the context")
	}
}

// The IDs of the trace of a run follow from the salt: the same salt, kept by
// the daemon, gives the same trace after a restart; another salt, or none,
// another one.
func TestTraceSalt(t *testing.T) {
	salt := []byte("0123456789abcdef")
	a, as := newIDGenerator(salt).run(7)
	b, bs := newIDGenerator(append([]byte(nil), salt...)).run(7)
	if a != b || as != bs {
		t.Errorf("the same salt: %s %s, %s %s", a, as, b, bs)
	}
	if c, _ := newIDGenerator([]byte("fedcba9876543210")).run(7); c == a {
		t.Error("another salt, the same trace")
	}
	if d, _ := newIDGenerator(nil).run(7); d == a {
		t.Error("no salt, the same trace")
	}
	if e, _ := newIDGenerator([]byte("short")).run(7); e == a {
		t.Error("a short salt was used")
	}
}
