package tracing

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"

	"github.com/upfluence/pkg/v2/limiter"
)

var (
	t0 = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)

	root = record.Span{
		Name:        "root",
		SpanContext: spanContext(1),
		StartTime:   t0,
		EndTime:     t0,
	}
)

type fakeLimiter struct {
	err     error
	cancels int
}

func (fl *fakeLimiter) Allow(context.Context, limiter.AllowOptions) (limiter.DoneFunc, error) {
	if fl.err != nil {
		return nil, fl.err
	}

	return func() {}, nil
}

func (fl *fakeLimiter) Reserve(context.Context, limiter.AllowOptions) (limiter.DoneFunc, limiter.CancelFunc, error) {
	if fl.err != nil {
		return nil, nil, fl.err
	}

	return func() {}, func() { fl.cancels++ }, nil
}

func newTracer() (tracing.Tracer, *tracingtest.Collector) {
	c := tracingtest.NewCollector()

	return tracing.NewTracer(
		tracing.WithCollector(c),
		tracing.WithIDGenerator(tracingtest.NewIDGenerator()),
		tracing.WithClock(tracingtest.NewClock(t0)),
	), c
}

func spanContext(span uint64) record.SpanContext {
	return record.SpanContext{
		TraceID:    tracingtest.TraceID(1),
		SpanID:     tracingtest.SpanID(span),
		TraceFlags: record.FlagsSampled,
	}
}

func limiterSpan(name string, sc, parent record.SpanContext, attrs ...record.Attribute) record.Span {
	return record.Span{
		Name:        name,
		SpanContext: sc,
		Parent:      parent,
		StartTime:   t0,
		EndTime:     t0,
		Attributes:  attrs,
	}
}

func spanAttributes(n int, noWait, allowed bool) []record.Attribute {
	return []record.Attribute{
		record.Int("limiter.n", n),
		record.Bool("limiter.no_wait", noWait),
		record.Bool("limiter.allowed", allowed),
	}
}

func canceledSpan(s record.Span) record.Span {
	s.Events = []record.Event{
		{
			Name: "exception",
			Time: t0,
			Attributes: []record.Attribute{
				record.String("exception.message", "context canceled"),
				record.String("exception.type", "*errors.errorString"),
			},
		},
	}
	s.Status = record.Status{
		Code:        record.StatusError,
		Description: "context canceled",
	}

	return s
}

func TestWrapLimiter(t *testing.T) {
	for _, tt := range []struct {
		name string

		haveOpts     []Option
		haveAllow    limiter.AllowOptions
		haveErr      error
		haveNoParent bool

		wantSpans []record.Span
	}{
		{
			name:      "allowed",
			haveAllow: limiter.AllowOptions{N: 2},
			wantSpans: []record.Span{
				limiterSpan(
					spanAllow,
					spanContext(2),
					spanContext(1),
					spanAttributes(2, false, true)...,
				),
				root,
			},
		},
		{
			name:      "allowed with attributes",
			haveOpts:  []Option{WithAttributes(record.String("limiter.name", "foo"))},
			haveAllow: limiter.AllowOptions{N: 1},
			wantSpans: []record.Span{
				limiterSpan(
					spanAllow,
					spanContext(2),
					spanContext(1),
					append(
						[]record.Attribute{record.String("limiter.name", "foo")},
						spanAttributes(1, false, true)...,
					)...,
				),
				root,
			},
		},
		{
			name:      "limited",
			haveAllow: limiter.AllowOptions{N: 1, NoWait: true},
			haveErr:   limiter.ErrLimited,
			wantSpans: []record.Span{
				limiterSpan(
					spanAllow,
					spanContext(2),
					spanContext(1),
					spanAttributes(1, true, false)...,
				),
				root,
			},
		},
		{
			name:      "context canceled while waiting",
			haveAllow: limiter.AllowOptions{N: 1},
			haveErr:   context.Canceled,
			wantSpans: []record.Span{
				canceledSpan(
					limiterSpan(
						spanAllow,
						spanContext(2),
						spanContext(1),
						spanAttributes(1, false, false)...,
					),
				),
				root,
			},
		},
		{
			name:         "no parent span",
			haveAllow:    limiter.AllowOptions{N: 1},
			haveNoParent: true,
		},
		{
			name:         "no parent span with root spans",
			haveOpts:     []Option{WithRootSpans()},
			haveAllow:    limiter.AllowOptions{N: 1},
			haveNoParent: true,
			wantSpans: []record.Span{
				limiterSpan(
					spanAllow,
					spanContext(1),
					record.SpanContext{},
					spanAttributes(1, false, true)...,
				),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				tracer, c = newTracer()
				ctx       = context.Background()
				span      = tracing.NoopSpan
				l         = WrapLimiter(
					&fakeLimiter{err: tt.haveErr},
					tracer,
					tt.haveOpts...,
				)
			)

			if !tt.haveNoParent {
				ctx, span = tracer.Start(ctx, "root")
			}

			_, err := l.Allow(ctx, tt.haveAllow)

			span.End()

			require.ErrorIs(t, err, tt.haveErr)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}

func TestWrapReserver(t *testing.T) {
	for _, tt := range []struct {
		name string

		haveErr    error
		haveCancel bool

		wantCancels int
		wantSpans   []record.Span
	}{
		{
			name: "reserved",
			wantSpans: []record.Span{
				limiterSpan(
					spanReserve,
					spanContext(2),
					spanContext(1),
					spanAttributes(1, false, true)...,
				),
				root,
			},
		},
		{
			name:        "reservation canceled",
			haveCancel:  true,
			wantCancels: 1,
			wantSpans: []record.Span{
				limiterSpan(
					spanReserve,
					spanContext(2),
					spanContext(1),
					append(
						[]record.Attribute{record.String("limiter.name", "foo")},
						spanAttributes(1, false, true)...,
					)...,
				),
				{
					Name:        "root",
					SpanContext: spanContext(1),
					StartTime:   t0,
					EndTime:     t0,
					Events: []record.Event{
						{
							Name: "limiter.cancel",
							Time: t0,
							Attributes: []record.Attribute{
								record.String("limiter.name", "foo"),
								record.Int("limiter.n", 1),
							},
						},
					},
				},
			},
		},
		{
			name:    "context canceled while waiting",
			haveErr: context.Canceled,
			wantSpans: []record.Span{
				canceledSpan(
					limiterSpan(
						spanReserve,
						spanContext(2),
						spanContext(1),
						spanAttributes(1, false, false)...,
					),
				),
				root,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				tracer, c = newTracer()
				fl        = fakeLimiter{err: tt.haveErr}
				opts      []Option
			)

			if tt.haveCancel {
				opts = append(
					opts,
					WithAttributes(record.String("limiter.name", "foo")),
				)
			}

			ctx, span := tracer.Start(context.Background(), "root")

			_, cancel, err := WrapReserver(&fl, tracer, opts...).Reserve(
				ctx,
				limiter.AllowOptions{N: 1},
			)

			require.ErrorIs(t, err, tt.haveErr)

			if tt.haveCancel {
				cancel()
			}

			span.End()

			assert.Equal(t, tt.wantCancels, fl.cancels)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}
