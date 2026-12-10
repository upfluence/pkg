package tracing

import (
	"context"

	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil"
	"github.com/upfluence/pkg/v2/pool"
)

const (
	spanExecute = "pool.execute"

	attrDiscarded = "pool.discarded"
)

// Executor runs functions with an entity of a pool, like pool.Executor, in a
// pool.execute span.
type Executor[T comparable] struct {
	pool pool.Pool[T]
	opts options
}

// NewExecutor returns an Executor. The pool.get span is not created by the
// Executor: use iopool.WithTracer or WrapPool for it.
func NewExecutor[T comparable](p pool.Pool[T], t tracing.Tracer, opts ...Option) *Executor[T] {
	o := newOptions(t, opts)

	// An execution is a unit of work, traced even without a parent span.
	o.RootSpans = true

	return &Executor[T]{pool: p, opts: o}
}

// Execute runs fn with the context carrying the pool.execute span.
func Execute[T comparable](ctx context.Context, p pool.Pool[T], t tracing.Tracer, fn func(context.Context, T) error, opts ...Option) error {
	return NewExecutor(p, t, opts...).Execute(ctx, fn)
}

// Execute gets an entity, runs fn with it and puts it back in the pool, or
// discards it, as pool.Executor does. The span covers the three steps and
// tells whether the entity was discarded.
func (e *Executor[T]) Execute(ctx context.Context, fn func(context.Context, T) error) error {
	ctx, span := e.opts.StartSpan(ctx, spanExecute)

	if !span.IsRecording() {
		err := pool.Execute(ctx, e.pool, fn, e.opts.executorOpts...)

		span.End()

		return err //nolint:wrapcheck
	}

	dp := discardPool[T]{Pool: e.pool}
	err := pool.Execute(ctx, &dp, fn, e.opts.executorOpts...)

	span.SetAttributes(record.Bool(attrDiscarded, dp.discarded))
	tracingutil.EndSpan(span, err)

	return err //nolint:wrapcheck
}

type discardPool[T any] struct {
	pool.Pool[T]

	discarded bool
}

func (p *discardPool[T]) Discard(v T) error {
	p.discarded = true

	return p.Pool.Discard(v) //nolint:wrapcheck
}
