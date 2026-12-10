// Package tracing traces the use of a limiter.Limiter or a limiter.Reserver
// with upfluence/tracing.
//
// Import it with an alias, e.g. limitertracing, since its name is the same
// as the one of github.com/upfluence/tracing.
package tracing

import (
	"context"
	"slices"

	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil"
	"github.com/upfluence/pkg/v2/limiter"
)

const (
	spanAllow   = "limiter.allow"
	spanReserve = "limiter.reserve"

	attrN       = "limiter.n"
	attrNoWait  = "limiter.no_wait"
	attrAllowed = "limiter.allowed"

	eventCancel = "limiter.cancel"
)

type options struct {
	tracingutil.Options
}

func newOptions(t tracing.Tracer, opts []Option) tracingutil.Options {
	var o = options{Options: tracingutil.Options{Tracer: t}}

	for _, opt := range opts {
		opt(&o)
	}

	return o.Options
}

// Option configures WrapLimiter and WrapReserver.
type Option func(*options)

// WithAttributes adds attributes to every span, e.g. the name of the
// limiter.
func WithAttributes(attrs ...record.Attribute) Option {
	return func(o *options) { o.Attributes = append(o.Attributes, attrs...) }
}

// WithRootSpans makes the spans be created even when the context carries no
// parent span. By default those calls are not traced, so that background
// work does not create a single span trace per call.
func WithRootSpans() Option {
	return func(o *options) { o.RootSpans = true }
}

func startSpan(ctx context.Context, o tracingutil.Options, name string, opts limiter.AllowOptions) (context.Context, tracing.Span) {
	ctx, span := o.StartSpan(ctx, name)

	if span.IsRecording() {
		span.SetAttributes(
			record.Int(attrN, opts.N),
			record.Bool(attrNoWait, opts.NoWait),
		)
	}

	return ctx, span
}

func endSpan(span tracing.Span, err error) {
	if span.IsRecording() {
		span.SetAttributes(record.Bool(attrAllowed, err == nil))
	}

	if errors.Is(err, limiter.ErrLimited) {
		err = nil
	}

	tracingutil.EndSpan(span, err)
}

type tracedLimiter struct {
	l       limiter.Limiter
	tracing tracingutil.Options
}

// WrapLimiter returns a limiter creating a limiter.allow span around each
// Allow. The span lasts as long as the call waits to be admitted.
//
// limiter.ErrLimited is an expected outcome: the span is not flagged as an
// error, limiter.allowed is false.
func WrapLimiter(l limiter.Limiter, t tracing.Tracer, opts ...Option) limiter.Limiter {
	return &tracedLimiter{l: l, tracing: newOptions(t, opts)}
}

func (l *tracedLimiter) Allow(ctx context.Context, opts limiter.AllowOptions) (limiter.DoneFunc, error) {
	ctx, span := startSpan(ctx, l.tracing, spanAllow, opts)

	done, err := l.l.Allow(ctx, opts)

	endSpan(span, err)

	return done, err //nolint:wrapcheck
}

type tracedReserver struct {
	r       limiter.Reserver
	tracing tracingutil.Options
}

// WrapReserver returns a reserver creating a limiter.reserve span around
// each Reserve, like WrapLimiter does. Canceling the reservation adds a
// limiter.cancel event to the span carried by the context given to Reserve,
// e.g. the one of the limiter/multi call undoing it.
func WrapReserver(r limiter.Reserver, t tracing.Tracer, opts ...Option) limiter.Reserver {
	return &tracedReserver{r: r, tracing: newOptions(t, opts)}
}

func (r *tracedReserver) Reserve(ctx context.Context, opts limiter.AllowOptions) (limiter.DoneFunc, limiter.CancelFunc, error) {
	parent := tracing.SpanFromContext(ctx)
	ctx, span := startSpan(ctx, r.tracing, spanReserve, opts)

	done, cancel, err := r.r.Reserve(ctx, opts)

	recording := span.IsRecording()

	endSpan(span, err)

	if err != nil {
		return nil, nil, err //nolint:wrapcheck
	}

	if !recording {
		return done, cancel, nil
	}

	attrs := append(
		slices.Clone(r.tracing.Attributes),
		record.Int(attrN, opts.N),
	)

	return done, func() {
		parent.AddEvent(eventCancel, attrs...)
		cancel()
	}, nil
}
