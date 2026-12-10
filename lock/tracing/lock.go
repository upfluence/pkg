// Package tracing traces the use of a lock.LockManager with
// upfluence/tracing.
//
// Import it with an alias, e.g. locktracing, since its name is the same as
// the one of github.com/upfluence/tracing.
package tracing

import (
	"context"
	"time"

	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/lock"
)

const (
	spanAcquire   = "lock.acquire"
	spanRelease   = "lock.release"
	spanKeepAlive = "lock.keep_alive"

	attrName     = "lock.name"
	attrOp       = "lock.op"
	attrNoWait   = "lock.no_wait"
	attrAcquired = "lock.acquired"
)

type options struct {
	attrs     []record.Attribute
	rootSpans bool
}

// Option configures WrapLockManager.
type Option func(*options)

// WithAttributes adds attributes to every span.
func WithAttributes(attrs ...record.Attribute) Option {
	return func(o *options) { o.attrs = append(o.attrs, attrs...) }
}

// WithRootSpans makes the spans be created even when the context carries no
// parent span. By default those calls are not traced, so that background
// work does not create a single span trace per call.
func WithRootSpans() Option {
	return func(o *options) { o.rootSpans = true }
}

type tracer struct {
	tracer tracing.Tracer
	opts   options
}

func (t *tracer) start(ctx context.Context, name string, attrs ...record.Attribute) (context.Context, tracing.Span) {
	if !t.opts.rootSpans && !tracing.SpanContextFromContext(ctx).IsValid() {
		return ctx, tracing.NoopSpan
	}

	return t.tracer.Start(
		ctx,
		name,
		tracing.WithAttributes(t.opts.attrs...),
		tracing.WithAttributes(attrs...),
	)
}

func endSpan(span tracing.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(record.StatusError, err.Error())
	}

	span.End()
}

type lockManager struct {
	lm lock.LockManager
	t  *tracer
}

// WrapLockManager returns a lock manager whose locks create a lock.acquire
// span on Acquire, and whose leases create a lock.release span on Release
// and a lock.keep_alive span on KeepAlive.
//
// A NoWait Acquire failing with lock.ErrAlreadyAcquired is an expected
// outcome: the span is not flagged as an error, lock.acquired is false.
func WrapLockManager(lm lock.LockManager, t tracing.Tracer, opts ...Option) lock.LockManager {
	var o options

	for _, opt := range opts {
		opt(&o)
	}

	return &lockManager{lm: lm, t: &tracer{tracer: t, opts: o}}
}

func (lm *lockManager) Lock(n string) lock.Lock {
	return &tracedLock{Lock: lm.lm.Lock(n), name: n, t: lm.t}
}

type tracedLock struct {
	lock.Lock

	name string
	t    *tracer
}

func (l *tracedLock) String() string { return l.name }

func (l *tracedLock) Acquire(ctx context.Context, opts lock.AcquireOptions) (lock.Lease, error) {
	ctx, span := l.t.start(
		ctx,
		spanAcquire,
		record.String(attrName, l.name),
		record.Stringer(attrOp, opts.Op),
		record.Bool(attrNoWait, opts.NoWait),
	)

	le, err := l.Lock.Acquire(ctx, opts)

	span.SetAttributes(record.Bool(attrAcquired, err == nil))

	if opts.NoWait && errors.Is(err, lock.ErrAlreadyAcquired) {
		span.End()

		return nil, err //nolint:wrapcheck
	}

	endSpan(span, err)

	if err != nil {
		return nil, err //nolint:wrapcheck
	}

	return &lease{Lease: le, name: l.name, t: l.t}, nil
}

type lease struct {
	lock.Lease

	name string
	t    *tracer
}

func (l *lease) Release(ctx context.Context) error {
	ctx, span := l.t.start(ctx, spanRelease, record.String(attrName, l.name))

	err := l.Lease.Release(ctx)

	endSpan(span, err)

	return err //nolint:wrapcheck
}

func (l *lease) KeepAlive(ctx context.Context, deadline time.Time) error {
	ctx, span := l.t.start(ctx, spanKeepAlive, record.String(attrName, l.name))

	err := l.Lease.KeepAlive(ctx, deadline)

	endSpan(span, err)

	return err //nolint:wrapcheck
}
