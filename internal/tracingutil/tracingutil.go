// Package tracingutil holds the helpers shared by the packages tracing
// their operations with upfluence/tracing.
package tracingutil

import (
	"context"

	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
)

// StartSpan starts a span with the tracer. When the context carries no
// parent span and rootSpans is false, no span is started and NoopSpan is
// returned, so that background work does not create a single span trace
// per call.
func StartSpan(ctx context.Context, t tracing.Tracer, rootSpans bool, name string, opts ...tracing.SpanOption) (context.Context, tracing.Span) {
	if !rootSpans && !tracing.SpanContextFromContext(ctx).IsValid() {
		return ctx, tracing.NoopSpan
	}

	return t.Start(ctx, name, opts...)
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
