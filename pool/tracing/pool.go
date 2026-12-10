// Package tracing traces the use of a pool.Pool with upfluence/tracing.
//
// Import it with an alias, e.g. pooltracing, since its name is the same as
// the one of github.com/upfluence/tracing.
package tracing

import (
	"context"

	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil"
	"github.com/upfluence/pkg/v2/pool"
)

const spanGet = "pool.get"

type options struct {
	attrs        []record.Attribute
	executorOpts []pool.ExecutorOption
	rootSpans    bool
}

func newOptions(opts []Option) options {
	var o options

	for _, opt := range opts {
		opt(&o)
	}

	return o
}

// Option configures WrapPool and NewExecutor.
type Option func(*options)

// WithAttributes adds attributes to every span.
func WithAttributes(attrs ...record.Attribute) Option {
	return func(o *options) { o.attrs = append(o.attrs, attrs...) }
}

// WithExecutorOptions sets the options of the pool.Executor wrapped by
// NewExecutor.
func WithExecutorOptions(opts ...pool.ExecutorOption) Option {
	return func(o *options) {
		o.executorOpts = append(o.executorOpts, opts...)
	}
}

// WithRootSpans makes WrapPool create a pool.get span even when the context
// carries no parent span. By default those calls are not traced, so that
// background work does not create a single span trace per Get.
func WithRootSpans() Option {
	return func(o *options) { o.rootSpans = true }
}

type tracedPool[T any] struct {
	pool.Pool[T]

	tracer    tracing.Tracer
	rootSpans bool
	spanOpts  []tracing.SpanOption
}

// WrapPool returns a pool creating a pool.get span around each Get. Put,
// Discard and Close are not traced as they take no context.
//
// An iopool.Pool traces Get itself with iopool.WithTracer, with more
// details, do not wrap it as well.
func WrapPool[T any](p pool.Pool[T], t tracing.Tracer, opts ...Option) pool.Pool[T] {
	o := newOptions(opts)

	return &tracedPool[T]{
		Pool:      p,
		tracer:    t,
		rootSpans: o.rootSpans,
		spanOpts:  []tracing.SpanOption{tracing.WithAttributes(o.attrs...)},
	}
}

func (p *tracedPool[T]) Get(ctx context.Context) (T, error) {
	ctx, span := tracingutil.StartSpan(
		ctx,
		p.tracer,
		p.rootSpans,
		spanGet,
		p.spanOpts...,
	)

	v, err := p.Pool.Get(ctx)

	tracingutil.EndSpan(span, err)

	return v, err //nolint:wrapcheck
}
