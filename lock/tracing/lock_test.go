package tracing

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors/errtest"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
	"github.com/upfluence/pkg/v2/lock"
	"github.com/upfluence/pkg/v2/lock/local"
)

func acquireAttributes(op string, noWait, acquired bool) spantest.SpanOption {
	return spantest.WithAttributes(
		record.String("lock.name", "foo"),
		record.String("lock.op", op),
		record.Bool("lock.no_wait", noWait),
		record.Bool("lock.acquired", acquired),
	)
}

func acquireSpan(opts ...spantest.SpanOption) record.Span {
	return spantest.Span(
		spanAcquire,
		spantest.SpanContext(1, 2),
		append(
			[]spantest.SpanOption{spantest.WithParent(spantest.SpanContext(1, 1))},
			opts...,
		)...,
	)
}

func noSetup(*testing.T, *local.LockManager) {}

func holdLock(t *testing.T, lm *local.LockManager) {
	le, err := lm.Lock("foo").Acquire(
		context.Background(),
		lock.AcquireOptions{Deadline: time.Now().Add(10 * time.Second)},
	)

	require.NoError(t, err)

	t.Cleanup(func() { assert.NoError(t, le.Release(context.Background())) })
}

func releaseLease(t *testing.T, le lock.Lease) {
	require.NotNil(t, le)
	assert.NoError(t, le.Release(context.Background()))
}

func noLease(t *testing.T, le lock.Lease) {
	assert.Nil(t, le)
}

func TestAcquire(t *testing.T) {
	for _, tt := range []struct {
		name string

		haveOpts    []Option
		haveSetup   func(*testing.T, *local.LockManager)
		haveContext spantest.ContextFunc
		haveAcquire lock.AcquireOptions
		haveTTL     time.Duration

		assertLease func(*testing.T, lock.Lease)
		assertErr   errtest.ErrorAssertion
		wantSpans   []record.Span
	}{
		{
			name:        "acquired",
			haveSetup:   noSetup,
			haveContext: spantest.ParentSpan,
			haveTTL:     10 * time.Second,
			assertLease: releaseLease,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				acquireSpan(acquireAttributes("write", false, true)),
				spantest.Root(),
			},
		},
		{
			name: "read lock with attributes",
			haveOpts: []Option{
				WithAttributes(record.String("service", "foo")),
			},
			haveSetup:   noSetup,
			haveContext: spantest.ParentSpan,
			haveAcquire: lock.AcquireOptions{Op: lock.Read},
			haveTTL:     10 * time.Second,
			assertLease: releaseLease,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				acquireSpan(
					spantest.WithAttributes(record.String("service", "foo")),
					acquireAttributes("read", false, true),
				),
				spantest.Root(),
			},
		},
		{
			name:        "no wait, already acquired",
			haveSetup:   holdLock,
			haveContext: spantest.ParentSpan,
			haveAcquire: lock.AcquireOptions{NoWait: true},
			haveTTL:     10 * time.Second,
			assertLease: noLease,
			assertErr:   errtest.ErrorEqual(lock.ErrAlreadyAcquired),
			wantSpans: []record.Span{
				acquireSpan(acquireAttributes("write", true, false)),
				spantest.Root(),
			},
		},
		{
			name:        "context canceled while waiting",
			haveSetup:   holdLock,
			haveContext: spantest.Canceled(spantest.ParentSpan),
			haveTTL:     10 * time.Second,
			assertLease: noLease,
			assertErr:   errtest.ErrorEqual(context.Canceled),
			wantSpans: []record.Span{
				acquireSpan(
					acquireAttributes("write", false, false),
					spantest.WithError(context.Canceled),
				),
				spantest.Root(),
			},
		},
		{
			name:        "deadline in the past",
			haveSetup:   noSetup,
			haveContext: spantest.ParentSpan,
			haveTTL:     -time.Second,
			assertLease: noLease,
			assertErr:   errtest.ErrorEqual(lock.ErrPastTime),
			wantSpans: []record.Span{
				acquireSpan(
					acquireAttributes("write", false, false),
					spantest.WithError(lock.ErrPastTime),
				),
				spantest.Root(),
			},
		},
		{
			name:        "no parent span",
			haveSetup:   noSetup,
			haveContext: spantest.NoParentSpan,
			haveTTL:     10 * time.Second,
			assertLease: releaseLease,
			assertErr:   errtest.NoError(),
		},
		{
			name:        "no parent span with root spans",
			haveOpts:    []Option{WithRootSpans()},
			haveSetup:   noSetup,
			haveContext: spantest.NoParentSpan,
			haveTTL:     10 * time.Second,
			assertLease: releaseLease,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					spanAcquire,
					spantest.SpanContext(1, 1),
					acquireAttributes("write", false, true),
				),
				spantest.Span(
					spanRelease,
					spantest.SpanContext(2, 2),
					spantest.WithAttributes(record.String("lock.name", "foo")),
				),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r  = spantest.NewRecorder()
				lm = &local.LockManager{}
			)

			tt.haveSetup(t, lm)

			ctx, span := tt.haveContext(r.Tracer)

			opts := tt.haveAcquire
			opts.Deadline = time.Now().Add(tt.haveTTL)

			le, err := WrapLockManager(lm, r.Tracer, tt.haveOpts...).
				Lock("foo").
				Acquire(ctx, opts)

			span.End()

			tt.assertLease(t, le)
			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}

func TestLease(t *testing.T) {
	var (
		nameAttributes = spantest.WithAttributes(record.String("lock.name", "foo"))
		acquire        = acquireSpan(acquireAttributes("write", false, true))
	)

	for _, tt := range []struct {
		name string

		haveFn func(context.Context, lock.Lease) error

		assertErr errtest.ErrorAssertion
		wantSpans []record.Span
	}{
		{
			name: "release",
			haveFn: func(ctx context.Context, le lock.Lease) error {
				return le.Release(ctx)
			},
			assertErr: errtest.NoError(),
			wantSpans: []record.Span{
				acquire,
				spantest.Span(
					spanRelease,
					spantest.SpanContext(1, 3),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					nameAttributes,
				),
				spantest.Root(),
			},
		},
		{
			name: "keep alive",
			haveFn: func(ctx context.Context, le lock.Lease) error {
				return le.KeepAlive(ctx, time.Now().Add(time.Minute))
			},
			assertErr: errtest.NoError(),
			wantSpans: []record.Span{
				acquire,
				spantest.Span(
					spanKeepAlive,
					spantest.SpanContext(1, 3),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					nameAttributes,
				),
				spantest.Root(),
			},
		},
		{
			name: "keep alive with a deadline in the past",
			haveFn: func(ctx context.Context, le lock.Lease) error {
				return le.KeepAlive(ctx, time.Now().Add(-time.Second))
			},
			assertErr: errtest.ErrorEqual(lock.ErrPastTime),
			wantSpans: []record.Span{
				acquire,
				spantest.Span(
					spanKeepAlive,
					spantest.SpanContext(1, 3),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					nameAttributes,
					spantest.WithError(lock.ErrPastTime),
				),
				spantest.Root(),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r         = spantest.NewRecorder()
				lm        = WrapLockManager(&local.LockManager{}, r.Tracer)
				ctx, span = spantest.ParentSpan(r.Tracer)
			)

			le, err := lm.Lock("foo").Acquire(
				ctx,
				lock.AcquireOptions{Deadline: time.Now().Add(10 * time.Second)},
			)

			require.NoError(t, err)

			t.Cleanup(func() { le.Release(context.Background()) }) //nolint:errcheck

			err = tt.haveFn(ctx, le)

			span.End()

			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}
