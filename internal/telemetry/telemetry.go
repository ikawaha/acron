// Package telemetry sends what the daemon does as OpenTelemetry data over
// OTLP/HTTP, for analysis in other tools (Grafana and the like): a trace of
// each run, metrics of the runs, the slots of the groups and the queue, and
// the log of the daemon.
// It sends nothing unless an endpoint is set, by telemetry.endpoint of
// config.yaml or the OTEL_EXPORTER_OTLP_* variables of the environment.
//
// The names follow the semantic conventions of OpenTelemetry where they
// have one (process.exit.code, error.type, service.*); those of acron are in
// the acron namespace. The prompt, the command and the output of a job are
// never sent, as they may hold secrets.
package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/ikawaha/acron/internal/store"
)

// Names of the instrumentation scope and of what acron sends.
const (
	scope = "github.com/ikawaha/acron"

	SpanRun     = "acron.job.run"     // a run, from when it was queued (or started) to its end
	SpanWait    = "acron.run.wait"    // its wait in the queue
	SpanProcess = "acron.run.process" // its check and its process

	MetricDuration   = "acron.run.duration"     // how long the runs took, from start to end
	MetricWait       = "acron.run.wait"         // how long they waited in the queue
	MetricRuns       = "acron.runs"             // the runs that ended, by status
	MetricSlotsUsed  = "acron.group.slots.used" // the slots of each group in use
	MetricSlotsLimit = "acron.group.slots.limit"
	MetricQueue      = "acron.queue.runs" // the runs that wait in the queue

	AttrJob     = attribute.Key("acron.job.name")
	AttrKind    = attribute.Key("acron.job.kind")
	AttrGroups  = attribute.Key("acron.job.groups")
	AttrTags    = attribute.Key("acron.job.tags")
	AttrGroup   = attribute.Key("acron.group.name")
	AttrRun     = attribute.Key("acron.run.id")
	AttrStatus  = attribute.Key("acron.run.status")
	AttrTrigger = attribute.Key("acron.run.trigger")
	AttrAttempt = attribute.Key("acron.run.attempt")
)

// Slots tells the slots of each group, in use and in all, and the runs that
// wait in the queue, for the gauges.
type Slots func(ctx context.Context) (used, limit map[string]int, queued int, err error)

// Telemetry sends the data of the runs. A nil *Telemetry sends nothing.
type Telemetry struct {
	tp     *sdktrace.TracerProvider
	mp     *sdkmetric.MeterProvider
	lp     *sdklog.LoggerProvider // nil when the log is not sent
	ids    *idGenerator           // of the traces of the runs; see RunContext
	tracer trace.Tracer
	dur    metric.Float64Histogram
	wait   metric.Float64Histogram
	runs   metric.Int64Counter
}

// Enabled tells whether there is an endpoint to send to: endpoint (from
// config.yaml), or the variables of the environment. OTEL_SDK_DISABLED=true
// turns it off.
func Enabled(endpoint string) bool {
	if strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true") {
		return false
	}
	if endpoint != "" {
		return true
	}
	for _, v := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"} {
		if os.Getenv(v) != "" {
			return true
		}
	}
	return false
}

// Option is an option of Start.
type Option func(*options)

type options struct{ salt []byte }

// WithTraceSalt has the IDs of the traces of runs follow from salt
// (SaltSize bytes), which the daemon keeps, rather than from a random value
// of each start: a run taken back after a restart keeps its trace.
func WithTraceSalt(salt []byte) Option { return func(o *options) { o.salt = salt } }

// Start starts sending to endpoint, the base URL of an OTLP/HTTP receiver
// (empty for the variables of the environment), as service acron of
// version. It returns nil, and sends nothing, when not Enabled.
func Start(ctx context.Context, endpoint, version, instance string, slots Slots, opts ...Option) (*Telemetry, error) {
	if !Enabled(endpoint) {
		return nil, nil
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	var topts []otlptracehttp.Option
	var mopts []otlpmetrichttp.Option
	var lopts []otlploghttp.Option
	if endpoint != "" && os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		base := strings.TrimRight(endpoint, "/")
		topts = append(topts, otlptracehttp.WithEndpointURL(base+"/v1/traces"))
		mopts = append(mopts, otlpmetrichttp.WithEndpointURL(base+"/v1/metrics"))
		lopts = append(lopts, otlploghttp.WithEndpointURL(base+"/v1/logs"))
	}
	te, err := otlptracehttp.New(ctx, topts...)
	if err != nil {
		return nil, err
	}
	me, err := otlpmetrichttp.New(ctx, mopts...)
	if err != nil {
		return nil, err
	}
	le, err := otlploghttp.New(ctx, lopts...)
	if err != nil {
		return nil, err
	}
	res, err := newResource(version, instance)
	if err != nil {
		return nil, err
	}
	ids := newIDGenerator(o.salt)
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(te), sdktrace.WithResource(res), sdktrace.WithIDGenerator(ids))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me)), sdkmetric.WithResource(res))
	t, err := newTelemetry(tp, mp, slots)
	if err != nil {
		return nil, err
	}
	t.ids = ids
	t.lp = sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewBatchProcessor(le)), sdklog.WithResource(res))
	return t, nil
}

// newResource is the resource of the telemetry of the daemon: the service
// acron of the version, and the instance that OTEL_RESOURCE_ATTRIBUTES
// gives as service.instance.id, or else instance (the name of the daemon in
// config.yaml), or else the host name, so that the data of daemons that send
// to the same place can be told apart.
func newResource(version, instance string) (*resource.Resource, error) {
	// resource.New, not resource.Default, which reads the environment only
	// once in the process.
	base, err := resource.New(context.Background(), resource.WithTelemetrySDK(), resource.WithFromEnv())
	if err != nil {
		return nil, err
	}
	res, err := resource.Merge(base, resource.NewSchemaless(
		semconv.ServiceName("acron"), semconv.ServiceVersion(version)))
	if err != nil {
		return nil, err
	}
	if _, ok := res.Set().Value(semconv.ServiceInstanceIDKey); ok {
		return res, nil
	}
	if instance != "" {
		return resource.Merge(res, resource.NewSchemaless(semconv.ServiceInstanceID(instance)))
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		return res, nil
	}
	return resource.Merge(res, resource.NewSchemaless(semconv.ServiceInstanceID(host)))
}

// LogHandler is the slog handler that sends the records of the log of the
// daemon as OTel log records; nil for a nil *Telemetry.
func (t *Telemetry) LogHandler() slog.Handler {
	if t == nil || t.lp == nil {
		return nil
	}
	return otelslog.NewHandler(scope, otelslog.WithLoggerProvider(t.lp))
}

// newTelemetry makes the instruments of the providers.
func newTelemetry(tp *sdktrace.TracerProvider, mp *sdkmetric.MeterProvider, slots Slots) (*Telemetry, error) {
	t := &Telemetry{tp: tp, mp: mp, tracer: tp.Tracer(scope)}
	m := mp.Meter(scope)
	var err error
	// Buckets from seconds to a day, as runs take from moments to hours.
	buckets := metric.WithExplicitBucketBoundaries(1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600, 7200, 14400, 43200, 86400)
	if t.dur, err = m.Float64Histogram(MetricDuration, metric.WithUnit("s"), buckets,
		metric.WithDescription("How long the runs took, from start to end, without the wait in the queue")); err != nil {
		return nil, err
	}
	if t.wait, err = m.Float64Histogram(MetricWait, metric.WithUnit("s"), buckets,
		metric.WithDescription("How long the runs waited in the queue for the slots of their groups")); err != nil {
		return nil, err
	}
	if t.runs, err = m.Int64Counter(MetricRuns, metric.WithUnit("{run}"),
		metric.WithDescription("The runs that ended, by job and status")); err != nil {
		return nil, err
	}
	used, err := m.Int64ObservableGauge(MetricSlotsUsed, metric.WithUnit("{slot}"), metric.WithDescription("The slots of each group in use"))
	if err != nil {
		return nil, err
	}
	limit, err := m.Int64ObservableGauge(MetricSlotsLimit, metric.WithUnit("{slot}"), metric.WithDescription("The slots of each group (max_concurrent)"))
	if err != nil {
		return nil, err
	}
	queue, err := m.Int64ObservableGauge(MetricQueue, metric.WithUnit("{run}"), metric.WithDescription("The runs that wait in the queue"))
	if err != nil {
		return nil, err
	}
	if slots != nil {
		_, err = m.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
			u, l, q, err := slots(ctx)
			if err != nil {
				return err
			}
			for g, n := range l {
				attrs := metric.WithAttributes(AttrGroup.String(g))
				o.ObserveInt64(limit, int64(n), attrs)
				o.ObserveInt64(used, int64(u[g]), attrs)
			}
			o.ObserveInt64(queue, int64(q))
			return nil
		}, used, limit, queue)
		if err != nil {
			return nil, err
		}
	}
	return t, nil
}

// RunFinished sends a run that ended: its trace, from when it was queued
// (or started) to its end, with its wait and its process as children, and
// its measures. Each attempt of a job that retries is a run of its own.
func (t *Telemetry) RunFinished(j *store.Job, r *store.Run) {
	if t == nil || r == nil {
		return
	}
	end := time.Now()
	if r.FinishedAt != nil {
		end = *r.FinishedAt
	}
	start := r.StartedAt
	if r.QueuedAt != nil && r.QueuedAt.Before(start) {
		start = *r.QueuedAt
	}
	attrs := []attribute.KeyValue{
		AttrJob.String(j.Name), AttrKind.String(j.Kind), AttrRun.Int64(r.ID),
		AttrStatus.String(r.Status), AttrTrigger.String(r.Trigger), AttrAttempt.Int(max(r.Attempt, 1)),
	}
	if len(j.Groups) > 0 {
		attrs = append(attrs, AttrGroups.StringSlice(j.Groups))
	}
	if len(j.Tags) > 0 {
		attrs = append(attrs, AttrTags.StringSlice(j.Tags))
	}
	if r.ExitCode != nil {
		attrs = append(attrs, semconv.ProcessExitCode(*r.ExitCode))
	}
	failed := r.Failed()
	if failed {
		kind := r.ErrorKind
		if kind == "" {
			kind = r.Status
		}
		attrs = append(attrs, semconv.ErrorTypeKey.String(kind))
	}
	// The root span has the IDs of RunContext.
	ctx, span := t.tracer.Start(context.WithValue(context.Background(), runKey{}, r.ID), SpanRun, trace.WithTimestamp(start), trace.WithAttributes(attrs...),
		trace.WithSpanKind(trace.SpanKindInternal))
	if r.QueuedAt != nil && r.QueuedAt.Before(r.StartedAt) {
		_, w := t.tracer.Start(ctx, SpanWait, trace.WithTimestamp(*r.QueuedAt))
		w.End(trace.WithTimestamp(r.StartedAt))
	}
	_, p := t.tracer.Start(ctx, SpanProcess, trace.WithTimestamp(r.StartedAt))
	p.End(trace.WithTimestamp(end))
	if failed {
		// The error of a run may hold text from outside (the answer of a
		// prompt job): only its kind is sent.
		span.SetStatus(codes.Error, r.Status)
	}
	span.End(trace.WithTimestamp(end))

	m := metric.WithAttributes(AttrJob.String(j.Name), AttrStatus.String(r.Status))
	t.runs.Add(context.Background(), 1, m)
	t.dur.Record(context.Background(), end.Sub(r.StartedAt).Seconds(), metric.WithAttributes(AttrJob.String(j.Name)))
	if r.QueuedAt != nil && r.QueuedAt.Before(r.StartedAt) {
		t.wait.Record(context.Background(), r.StartedAt.Sub(*r.QueuedAt).Seconds(), metric.WithAttributes(AttrJob.String(j.Name)))
	}
}

// Shutdown sends what is left and stops.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil {
		return nil
	}
	err := errors.Join(t.tp.Shutdown(ctx), t.mp.Shutdown(ctx))
	if t.lp != nil {
		err = errors.Join(err, t.lp.Shutdown(ctx))
	}
	return err
}
