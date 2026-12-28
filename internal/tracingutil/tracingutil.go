// Package tracingutil holds the helpers shared by the packages tracing
// their operations with upfluence/tracing.
package tracingutil

import (
	"context"

	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
)

// Options configures how a package traces its operations. The zero value
// traces nothing.
type Options struct {
	// Tracer creates the spans, nil disables tracing.
	Tracer tracing.Tracer

	// RootSpans makes StartSpan create spans even when the context carries
	// no parent span. By default those calls are not traced, so that
	// background work does not create a single span trace per call.
	RootSpans bool

	// Attributes are added to every span.
	Attributes []record.Attribute
}

// StartSpan starts a span named name, with the attributes of the options
// and attrs. NoopSpan is returned when there is no tracer, or when the
// context carries no parent span and RootSpans is false.
func (o Options) StartSpan(ctx context.Context, name string, attrs ...record.Attribute) (context.Context, tracing.Span) {
	if o.Tracer == nil {
		return ctx, tracing.NoopSpan
	}

	if !o.RootSpans && !tracing.SpanContextFromContext(ctx).IsValid() {
		return ctx, tracing.NoopSpan
	}

	return o.Tracer.Start(
		ctx,
		name,
		tracing.WithAttributes(o.Attributes...),
		tracing.WithAttributes(attrs...),
	)
}

// EndSpan ends the span. A non nil error is recorded on the span and sets
// its status to error.
func EndSpan(span tracing.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(record.StatusError, err.Error())
	}

	span.End()
}
