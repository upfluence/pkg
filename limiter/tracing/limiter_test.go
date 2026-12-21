package tracing

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/upfluence/errors/errtest"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
	"github.com/upfluence/pkg/v2/limiter"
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

func limiterSpan(name string, noWait, allowed bool, opts ...spantest.SpanOption) record.Span {
	return spantest.Span(
		name,
		spantest.SpanContext(1, 2),
		append(
			[]spantest.SpanOption{
				spantest.WithParent(spantest.SpanContext(1, 1)),
				spantest.WithAttributes(
					record.Int("limiter.n", 1),
					record.Bool("limiter.no_wait", noWait),
					record.Bool("limiter.allowed", allowed),
				),
			},
			opts...,
		)...,
	)
}

func cancelReservation(cancel limiter.CancelFunc) { cancel() }

func keepReservation(limiter.CancelFunc) {}

func TestWrapLimiter(t *testing.T) {
	for _, tt := range []struct {
		name string

		haveOpts     []Option
		haveContext  spantest.ContextFunc
		haveAllow    limiter.AllowOptions
		haveAllowErr error

		wantDone  bool
		assertErr errtest.ErrorAssertion
		wantSpans []record.Span
	}{
		{
			name:        "allowed",
			haveContext: spantest.ParentSpan,
			haveAllow:   limiter.AllowOptions{N: 2},
			wantDone:    true,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					spanAllow,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithAttributes(
						record.Int("limiter.n", 2),
						record.Bool("limiter.no_wait", false),
						record.Bool("limiter.allowed", true),
					),
				),
				spantest.Root(),
			},
		},
		{
			name: "allowed with attributes",
			haveOpts: []Option{
				WithAttributes(record.String("limiter.name", "foo")),
			},
			haveContext: spantest.ParentSpan,
			haveAllow:   limiter.AllowOptions{N: 1},
			wantDone:    true,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					spanAllow,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithAttributes(
						record.String("limiter.name", "foo"),
						record.Int("limiter.n", 1),
						record.Bool("limiter.no_wait", false),
						record.Bool("limiter.allowed", true),
					),
				),
				spantest.Root(),
			},
		},
		{
			name:         "limited",
			haveContext:  spantest.ParentSpan,
			haveAllow:    limiter.AllowOptions{N: 1, NoWait: true},
			haveAllowErr: limiter.ErrLimited,
			assertErr:    errtest.ErrorEqual(limiter.ErrLimited),
			wantSpans: []record.Span{
				limiterSpan(spanAllow, true, false),
				spantest.Root(),
			},
		},
		{
			name:         "context canceled while waiting",
			haveContext:  spantest.ParentSpan,
			haveAllow:    limiter.AllowOptions{N: 1},
			haveAllowErr: context.Canceled,
			assertErr:    errtest.ErrorEqual(context.Canceled),
			wantSpans: []record.Span{
				limiterSpan(
					spanAllow,
					false,
					false,
					spantest.WithError(context.Canceled),
				),
				spantest.Root(),
			},
		},
		{
			name:        "no parent span",
			haveContext: spantest.NoParentSpan,
			haveAllow:   limiter.AllowOptions{N: 1},
			wantDone:    true,
			assertErr:   errtest.NoError(),
		},
		{
			name:        "no parent span with root spans",
			haveOpts:    []Option{WithRootSpans()},
			haveContext: spantest.NoParentSpan,
			haveAllow:   limiter.AllowOptions{N: 1},
			wantDone:    true,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					spanAllow,
					spantest.SpanContext(1, 1),
					spantest.WithAttributes(
						record.Int("limiter.n", 1),
						record.Bool("limiter.no_wait", false),
						record.Bool("limiter.allowed", true),
					),
				),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r         = spantest.NewRecorder()
				ctx, span = tt.haveContext(r.Tracer)
				l         = WrapLimiter(
					&fakeLimiter{err: tt.haveAllowErr},
					r.Tracer,
					tt.haveOpts...,
				)
			)

			done, err := l.Allow(ctx, tt.haveAllow)

			span.End()

			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.wantDone, done != nil)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}

func TestWrapReserver(t *testing.T) {
	for _, tt := range []struct {
		name string

		haveOpts       []Option
		haveReserveErr error
		haveCancel     func(limiter.CancelFunc)

		wantDone    bool
		wantCancels int
		assertErr   errtest.ErrorAssertion
		wantSpans   []record.Span
	}{
		{
			name:       "reserved",
			haveCancel: keepReservation,
			wantDone:   true,
			assertErr:  errtest.NoError(),
			wantSpans: []record.Span{
				limiterSpan(spanReserve, false, true),
				spantest.Root(),
			},
		},
		{
			name: "reservation canceled",
			haveOpts: []Option{
				WithAttributes(record.String("limiter.name", "foo")),
			},
			haveCancel:  cancelReservation,
			wantDone:    true,
			wantCancels: 1,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					spanReserve,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithAttributes(
						record.String("limiter.name", "foo"),
						record.Int("limiter.n", 1),
						record.Bool("limiter.no_wait", false),
						record.Bool("limiter.allowed", true),
					),
				),
				spantest.Root(
					spantest.WithEvents(
						spantest.Event(
							"limiter.cancel",
							record.String("limiter.name", "foo"),
							record.Int("limiter.n", 1),
						),
					),
				),
			},
		},
		{
			name:           "context canceled while waiting",
			haveReserveErr: context.Canceled,
			haveCancel:     keepReservation,
			assertErr:      errtest.ErrorEqual(context.Canceled),
			wantSpans: []record.Span{
				limiterSpan(
					spanReserve,
					false,
					false,
					spantest.WithError(context.Canceled),
				),
				spantest.Root(),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r         = spantest.NewRecorder()
				fl        = fakeLimiter{err: tt.haveReserveErr}
				ctx, span = spantest.ParentSpan(r.Tracer)
			)

			done, cancel, err := WrapReserver(&fl, r.Tracer, tt.haveOpts...).Reserve(
				ctx,
				limiter.AllowOptions{N: 1},
			)

			tt.haveCancel(cancel)
			span.End()

			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.wantDone, done != nil)
			assert.Equal(t, tt.wantCancels, fl.cancels)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}
