package tracingutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
)

func withTracer(o Options) func(tracing.Tracer) Options {
	return func(t tracing.Tracer) Options {
		o.Tracer = t

		return o
	}
}

func noTracer(tracing.Tracer) Options { return Options{} }

func TestOptionsStartSpan(t *testing.T) {
	const spanName = "foo"

	errFoo := errors.New("foo failed")

	for _, tt := range []struct {
		name string

		haveOptions func(tracing.Tracer) Options
		haveContext spantest.ContextFunc
		haveErr     error

		wantSpanContext record.SpanContext
		wantSpans       []record.Span
	}{
		{
			name:            "child span",
			haveOptions:     withTracer(Options{}),
			haveContext:     spantest.ParentSpan,
			wantSpanContext: spantest.SpanContext(1, 2),
			wantSpans: []record.Span{
				spantest.Span(
					spanName,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithAttributes(record.Bool("bar", true)),
				),
				spantest.Root(),
			},
		},
		{
			name: "child span with the attributes of the options",
			haveOptions: withTracer(
				Options{Attributes: []record.Attribute{record.String("baz", "qux")}},
			),
			haveContext:     spantest.ParentSpan,
			wantSpanContext: spantest.SpanContext(1, 2),
			wantSpans: []record.Span{
				spantest.Span(
					spanName,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithAttributes(
						record.String("baz", "qux"),
						record.Bool("bar", true),
					),
				),
				spantest.Root(),
			},
		},
		{
			name:            "child span with an error",
			haveOptions:     withTracer(Options{}),
			haveContext:     spantest.ParentSpan,
			haveErr:         errFoo,
			wantSpanContext: spantest.SpanContext(1, 2),
			wantSpans: []record.Span{
				spantest.Span(
					spanName,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithAttributes(record.Bool("bar", true)),
					spantest.WithError(errFoo),
				),
				spantest.Root(),
			},
		},
		{
			name:            "no tracer",
			haveOptions:     noTracer,
			haveContext:     spantest.ParentSpan,
			wantSpanContext: spantest.SpanContext(1, 1),
			wantSpans:       []record.Span{spantest.Root()},
		},
		{
			name:        "no parent span",
			haveOptions: withTracer(Options{}),
			haveContext: spantest.NoParentSpan,
		},
		{
			name:            "no parent span with root spans",
			haveOptions:     withTracer(Options{RootSpans: true}),
			haveContext:     spantest.NoParentSpan,
			wantSpanContext: spantest.SpanContext(1, 1),
			wantSpans: []record.Span{
				spantest.Span(
					spanName,
					spantest.SpanContext(1, 1),
					spantest.WithAttributes(record.Bool("bar", true)),
				),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := spantest.NewRecorder()
			ctx, parent := tt.haveContext(r.Tracer)

			ctx, span := tt.haveOptions(r.Tracer).StartSpan(
				ctx,
				spanName,
				record.Bool("bar", true),
			)

			EndSpan(span, tt.haveErr)
			parent.End()

			assert.Equal(t, tt.wantSpanContext, tracing.SpanContextFromContext(ctx))
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}
