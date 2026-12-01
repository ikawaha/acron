package telemetry

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/ikawaha/acron/internal/store"
)

func TestRunFinished(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	reader := sdkmetric.NewManualReader()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	tel, err := newTelemetry(tp, mp, func(context.Context) (map[string]int, map[string]int, int, error) {
		return map[string]int{"api": 1}, map[string]int{"api": 2, "db": 1}, 3, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	j := &store.Job{Name: "review", Kind: store.KindPrompt, Groups: []string{"api"}, Tags: []string{"gh"}, Prompt: "a secret prompt"}
	queued := time.Now().Add(-10 * time.Minute)
	start, end := queued.Add(4*time.Minute), queued.Add(9*time.Minute)
	code := 1
	tel.RunFinished(j, &store.Run{ID: 7, JobID: 1, Trigger: store.TriggerSchedule, Status: store.StatusFailed, QueuedAt: &queued,
		StartedAt: start, FinishedAt: &end, ExitCode: &code, Error: "outside text", ErrorKind: store.ErrorTransient, Attempt: 1})

	got := spans.GetSpans()
	if len(got) != 3 {
		t.Fatalf("spans = %d", len(got))
	}
	by := map[string]tracetest.SpanStub{}
	for _, s := range got {
		by[s.Name] = s
	}
	run := by[SpanRun]
	if !run.StartTime.Equal(queued) || !run.EndTime.Equal(end) || run.Status.Code != codes.Error {
		t.Errorf("run span %s - %s, status %v", run.StartTime, run.EndTime, run.Status)
	}
	attrs := map[attribute.Key]attribute.Value{}
	for _, a := range run.Attributes {
		attrs[a.Key] = a.Value
	}
	if attrs[AttrJob].AsString() != "review" || attrs[AttrStatus].AsString() != "failed" || attrs["process.exit.code"].AsInt64() != 1 ||
		attrs["error.type"].AsString() != "transient" || attrs[AttrRun].AsInt64() != 7 || attrs[AttrGroups].AsStringSlice()[0] != "api" {
		t.Errorf("attributes = %v", run.Attributes)
	}
	for _, a := range run.Attributes {
		if v := a.Value.String(); strings.Contains(v, "secret") || strings.Contains(v, "outside") {
			t.Errorf("the span holds %s = %s", a.Key, v)
		}
	}
	if w := by[SpanWait]; !w.StartTime.Equal(queued) || !w.EndTime.Equal(start) || w.Parent.SpanID() != run.SpanContext.SpanID() {
		t.Errorf("wait span %s - %s", w.StartTime, w.EndTime)
	}
	if p := by[SpanProcess]; !p.StartTime.Equal(start) || !p.EndTime.Equal(end) {
		t.Errorf("process span %s - %s", p.StartTime, p.EndTime)
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	ms := map[string]metricdata.Metrics{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			ms[m.Name] = m
		}
	}
	if h := ms[MetricDuration].Data.(metricdata.Histogram[float64]); len(h.DataPoints) != 1 || h.DataPoints[0].Sum != 300 || ms[MetricDuration].Unit != "s" {
		t.Errorf("duration = %+v", h.DataPoints)
	}
	if h := ms[MetricWait].Data.(metricdata.Histogram[float64]); len(h.DataPoints) != 1 || h.DataPoints[0].Sum != 240 {
		t.Errorf("wait = %+v", h.DataPoints)
	}
	if c := ms[MetricRuns].Data.(metricdata.Sum[int64]); len(c.DataPoints) != 1 || c.DataPoints[0].Value != 1 {
		t.Errorf("runs = %+v", c.DataPoints)
	}
	if g := ms[MetricSlotsLimit].Data.(metricdata.Gauge[int64]); len(g.DataPoints) != 2 {
		t.Errorf("slot limits = %+v", g.DataPoints)
	}
	if g := ms[MetricSlotsUsed].Data.(metricdata.Gauge[int64]); len(g.DataPoints) != 2 {
		t.Errorf("slots used = %+v", g.DataPoints)
	}
	if g := ms[MetricQueue].Data.(metricdata.Gauge[int64]); len(g.DataPoints) != 1 || g.DataPoints[0].Value != 3 {
		t.Errorf("queue = %+v", g.DataPoints)
	}

	// A run that did not wait has no wait.
	spans.Reset()
	tel.RunFinished(j, &store.Run{ID: 8, Status: store.StatusSuccess, StartedAt: start, FinishedAt: &end})
	if got := spans.GetSpans(); len(got) != 2 {
		t.Errorf("spans of a run that did not wait = %d", len(got))
	}
}

func TestEnabled(t *testing.T) {
	for _, v := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "OTEL_SDK_DISABLED"} {
		t.Setenv(v, "")
	}
	if Enabled("") {
		t.Error("enabled with nothing set")
	}
	if !Enabled("http://localhost:4318") {
		t.Error("not enabled by the endpoint of config.yaml")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://localhost:4318")
	if !Enabled("") {
		t.Error("not enabled by the environment")
	}
	t.Setenv("OTEL_SDK_DISABLED", "true")
	if Enabled("http://localhost:4318") {
		t.Error("enabled though OTEL_SDK_DISABLED")
	}
	var tel *Telemetry
	tel.RunFinished(&store.Job{}, &store.Run{}) // a nil one sends nothing
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Error(err)
	}
}

// TestStart sends to a receiver of OTLP/HTTP at the endpoint of config.yaml.
func TestStart(t *testing.T) {
	for _, v := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "OTEL_SDK_DISABLED"} {
		t.Setenv(v, "")
	}
	var mu sync.Mutex
	paths := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths[r.URL.Path]++
		mu.Unlock()
	}))
	defer srv.Close()
	tel, err := Start(context.Background(), srv.URL, "test", "", nil)
	if err != nil || tel == nil {
		t.Fatalf("Start = %v, %v", tel, err)
	}
	end := time.Now()
	tel.RunFinished(&store.Job{Name: "a"}, &store.Run{ID: 1, Status: store.StatusSuccess, StartedAt: end.Add(-time.Second), FinishedAt: &end})
	slog.New(tel.LogHandler()).Info("a record of the log", "job", "a")
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if paths["/v1/traces"] == 0 || paths["/v1/metrics"] == 0 || paths["/v1/logs"] == 0 {
		t.Errorf("the receiver got %v", paths)
	}
}
