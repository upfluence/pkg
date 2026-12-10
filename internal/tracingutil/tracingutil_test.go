package tracingutil

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"
)

func TestOptionsStartSpan(t *testing.T) {
	const spanName = "foo"

	var (
		t0 = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)

		sc = func(span uint64) record.SpanContext {
			return record.SpanContext{
				TraceID:    tracingtest.TraceID(1),
				SpanID:     tracingtest.SpanID(span),
				TraceFlags: record.FlagsSampled,
			}
		}
		root = record.Span{
			Name:        "root",
			SpanContext: sc(1),
			StartTime:   t0,
			EndTime:     t0,
		}
	)

	for _, tt := range []struct {
		name string

		haveNoTracer   bool
		haveRootSpans  bool
		haveAttributes []record.Attribute
		haveParent     bool
		haveErr        error

		wantSpans []record.Span
	}{
		{
			name:       "child span",
			haveParent: true,
			wantSpans: []record.Span{
				{
					Name:        spanName,
					SpanContext: sc(2),
					Parent:      sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  []record.Attribute{record.Bool("bar", true)},
				},
				root,
			},
		},
		{
			name:           "child span with the attributes of the options",
			haveAttributes: []record.Attribute{record.String("baz", "qux")},
			haveParent:     true,
			wantSpans: []record.Span{
				{
					Name:        spanName,
					SpanContext: sc(2),
					Parent:      sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes: []record.Attribute{
						record.String("baz", "qux"),
						record.Bool("bar", true),
					},
				},
				root,
			},
		},
		{
			name:       "child span with an error",
			haveParent: true,
			haveErr:    errors.New("foo failed"),
			wantSpans: []record.Span{
				{
					Name:        spanName,
					SpanContext: sc(2),
					Parent:      sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  []record.Attribute{record.Bool("bar", true)},
					Events: []record.Event{
						{
							Name: "exception",
							Time: t0,
							Attributes: []record.Attribute{
								record.String("exception.message", "foo failed"),
								record.String("exception.type", "*opaque.opaqueError"),
							},
						},
					},
					Status: record.Status{
						Code:        record.StatusError,
						Description: "foo failed",
					},
				},
				root,
			},
		},
		{
			name:         "no tracer",
			haveNoTracer: true,
			haveParent:   true,
			wantSpans:    []record.Span{root},
		},
		{
			name: "no parent span",
		},
		{
			name:          "no parent span with root spans",
			haveRootSpans: true,
			wantSpans: []record.Span{
				{
					Name:        spanName,
					SpanContext: sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  []record.Attribute{record.Bool("bar", true)},
				},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				c      = tracingtest.NewCollector()
				tracer = tracing.NewTracer(
					tracing.WithCollector(c),
					tracing.WithIDGenerator(tracingtest.NewIDGenerator()),
					tracing.WithClock(tracingtest.NewClock(t0)),
				)

				ctx    = context.Background()
				parent = tracing.NoopSpan
				opts   = Options{
					Tracer:     tracer,
					RootSpans:  tt.haveRootSpans,
					Attributes: tt.haveAttributes,
				}
			)

			if tt.haveNoTracer {
				opts.Tracer = nil
			}

			if tt.haveParent {
				ctx, parent = tracer.Start(ctx, "root")
			}

			_, span := opts.StartSpan(ctx, spanName, record.Bool("bar", true))

			EndSpan(span, tt.haveErr)
			parent.End()

			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}
