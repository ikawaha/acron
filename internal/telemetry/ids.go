package telemetry

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"

	"go.opentelemetry.io/otel/trace"
)

// The trace of a run has IDs that follow from the ID of the run, so that
// the records of the log written while the run goes on carry the trace that
// is sent when it ends (RunFinished builds the spans of a run only then).
// They follow from a random value too, so that the runs of other daemons,
// with other databases, have other traces. The daemon keeps the value in its
// database (WithTraceSalt), so that a run taken back by a daemon started
// again keeps its trace, and the records of its log written before.

// runKey is the key of the context of RunFinished that tells the run whose
// trace the root span starts.
type runKey struct{}

// idGenerator makes the IDs of the spans: those of the root span of a run
// from the ID of the run, and random ones for the others.
type idGenerator struct{ salt [16]byte }

// newIDGenerator follows from salt, when it is 16 bytes, or from a random
// value of its own.
func newIDGenerator(salt []byte) *idGenerator {
	g := &idGenerator{}
	if len(salt) == len(g.salt) {
		copy(g.salt[:], salt)
	} else {
		_, _ = rand.Read(g.salt[:])
	}
	return g
}

// SaltSize is the size of the value the IDs of the traces follow from.
const SaltSize = 16

// run is the trace ID of run id, and the span ID of its root span.
func (g *idGenerator) run(id int64) (trace.TraceID, trace.SpanID) {
	var b [24]byte
	copy(b[:], g.salt[:])
	binary.BigEndian.PutUint64(b[16:], uint64(id))
	h := sha256.Sum256(b[:])
	var tid trace.TraceID
	var sid trace.SpanID
	copy(tid[:], h[:16])
	copy(sid[:], h[16:24])
	if !tid.IsValid() || !sid.IsValid() {
		tid[0], sid[0] = 1, 1 // all zero is not an ID
	}
	return tid, sid
}

func (g *idGenerator) NewIDs(ctx context.Context) (trace.TraceID, trace.SpanID) {
	if id, ok := ctx.Value(runKey{}).(int64); ok {
		return g.run(id)
	}
	var tid trace.TraceID
	_, _ = rand.Read(tid[:])
	return tid, g.NewSpanID(ctx, tid)
}

func (g *idGenerator) NewSpanID(context.Context, trace.TraceID) trace.SpanID {
	var sid trace.SpanID
	for !sid.IsValid() {
		_, _ = rand.Read(sid[:])
	}
	return sid
}

// RunContext is ctx with the trace of run id, as its root span will have
// it, for the records of the log about the run; ctx itself for a nil
// *Telemetry.
func (t *Telemetry) RunContext(ctx context.Context, id int64) context.Context {
	if t == nil || t.ids == nil {
		return ctx
	}
	tid, sid := t.ids.run(id)
	return trace.ContextWithSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled,
	}))
}
