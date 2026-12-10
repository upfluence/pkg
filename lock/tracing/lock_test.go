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

	"github.com/upfluence/pkg/v2/lock"
	"github.com/upfluence/pkg/v2/lock/local"
)

var t0 = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)

func newTracer(c *tracingtest.Collector) tracing.Tracer {
	return tracing.NewTracer(
		tracing.WithCollector(c),
		tracing.WithIDGenerator(tracingtest.NewIDGenerator()),
		tracing.WithClock(tracingtest.NewClock(t0)),
	)
}

func spanContext(trace, span uint64) record.SpanContext {
	return record.SpanContext{
		TraceID:    tracingtest.TraceID(trace),
		SpanID:     tracingtest.SpanID(span),
		TraceFlags: record.FlagsSampled,
	}
}

func errorEvent(err error, typ string) record.Event {
	return record.Event{
		Name: "exception",
		Time: t0,
		Attributes: []record.Attribute{
			record.String("exception.message", err.Error()),
			record.String("exception.type", typ),
		},
	}
}

func errorStatus(err error) record.Status {
	return record.Status{Code: record.StatusError, Description: err.Error()}
}

func TestAcquire(t *testing.T) {
	var (
		root = record.Span{
			Name:        "root",
			SpanContext: spanContext(1, 1),
			StartTime:   t0,
			EndTime:     t0,
		}
		acquireAttrs = func(op string, noWait, acquired bool) []record.Attribute {
			return []record.Attribute{
				record.String("lock.name", "foo"),
				record.String("lock.op", op),
				record.Bool("lock.no_wait", noWait),
				record.Bool("lock.acquired", acquired),
			}
		}
	)

	for _, tt := range []struct {
		name string

		haveOpts     []Option
		haveAcquire  lock.AcquireOptions
		haveTTL      time.Duration
		haveHeld     bool
		haveCanceled bool
		haveNoParent bool

		wantErr   error
		wantSpans []record.Span
	}{
		{
			name: "acquired",
			wantSpans: []record.Span{
				{
					Name:        spanAcquire,
					SpanContext: spanContext(1, 2),
					Parent:      spanContext(1, 1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  acquireAttrs("write", false, true),
				},
				root,
			},
		},
		{
			name:        "read lock with attributes",
			haveOpts:    []Option{WithAttributes(record.String("service", "foo"))},
			haveAcquire: lock.AcquireOptions{Op: lock.Read},
			wantSpans: []record.Span{
				{
					Name:        spanAcquire,
					SpanContext: spanContext(1, 2),
					Parent:      spanContext(1, 1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes: append(
						[]record.Attribute{record.String("service", "foo")},
						acquireAttrs("read", false, true)...,
					),
				},
				root,
			},
		},
		{
			name:        "no wait, already acquired",
			haveAcquire: lock.AcquireOptions{NoWait: true},
			haveHeld:    true,
			wantErr:     lock.ErrAlreadyAcquired,
			wantSpans: []record.Span{
				{
					Name:        spanAcquire,
					SpanContext: spanContext(1, 2),
					Parent:      spanContext(1, 1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  acquireAttrs("write", true, false),
				},
				root,
			},
		},
		{
			name:         "context canceled while waiting",
			haveHeld:     true,
			haveCanceled: true,
			wantErr:      context.Canceled,
			wantSpans: []record.Span{
				{
					Name:        spanAcquire,
					SpanContext: spanContext(1, 2),
					Parent:      spanContext(1, 1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  acquireAttrs("write", false, false),
					Events: []record.Event{
						errorEvent(context.Canceled, "*errors.errorString"),
					},
					Status: errorStatus(context.Canceled),
				},
				root,
			},
		},
		{
			name:    "deadline in the past",
			haveTTL: -time.Second,
			wantErr: lock.ErrPastTime,
			wantSpans: []record.Span{
				{
					Name:        spanAcquire,
					SpanContext: spanContext(1, 2),
					Parent:      spanContext(1, 1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  acquireAttrs("write", false, false),
					Events: []record.Event{
						errorEvent(lock.ErrPastTime, "*opaque.opaqueError"),
					},
					Status: errorStatus(lock.ErrPastTime),
				},
				root,
			},
		},
		{
			name:         "no parent span",
			haveNoParent: true,
		},
		{
			name:         "no parent span with root spans",
			haveOpts:     []Option{WithRootSpans()},
			haveNoParent: true,
			wantSpans: []record.Span{
				{
					Name:        spanAcquire,
					SpanContext: spanContext(1, 1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  acquireAttrs("write", false, true),
				},
				{
					Name:        spanRelease,
					SpanContext: spanContext(2, 2),
					StartTime:   t0,
					EndTime:     t0,
					Attributes: []record.Attribute{
						record.String("lock.name", "foo"),
					},
				},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				c      = tracingtest.NewCollector()
				tracer = newTracer(c)
				lm     = &local.LockManager{}
				ctx    = context.Background()
				span   = tracing.NoopSpan
				ttl    = 10 * time.Second
			)

			if tt.haveTTL != 0 {
				ttl = tt.haveTTL
			}

			if tt.haveHeld {
				le, err := lm.Lock("foo").Acquire(
					ctx,
					lock.AcquireOptions{Deadline: time.Now().Add(10 * time.Second)},
				)

				require.NoError(t, err)

				defer le.Release(ctx) //nolint:errcheck
			}

			if !tt.haveNoParent {
				ctx, span = tracer.Start(ctx, "root")
			}

			if tt.haveCanceled {
				var cancel context.CancelFunc

				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}

			opts := tt.haveAcquire
			opts.Deadline = time.Now().Add(ttl)

			le, err := WrapLockManager(lm, tracer, tt.haveOpts...).
				Lock("foo").
				Acquire(ctx, opts)

			span.End()

			require.ErrorIs(t, err, tt.wantErr)

			if err == nil {
				require.NoError(t, le.Release(context.Background()))
			}

			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}

func TestLease(t *testing.T) {
	var (
		nameAttrs = []record.Attribute{record.String("lock.name", "foo")}
		root      = record.Span{
			Name:        "root",
			SpanContext: spanContext(1, 1),
			StartTime:   t0,
			EndTime:     t0,
		}
		acquire = record.Span{
			Name:        spanAcquire,
			SpanContext: spanContext(1, 2),
			Parent:      spanContext(1, 1),
			StartTime:   t0,
			EndTime:     t0,
			Attributes: []record.Attribute{
				record.String("lock.name", "foo"),
				record.String("lock.op", "write"),
				record.Bool("lock.no_wait", false),
				record.Bool("lock.acquired", true),
			},
		}
	)

	for _, tt := range []struct {
		name string

		haveFn func(context.Context, lock.Lease) error

		wantErr   error
		wantSpans []record.Span
	}{
		{
			name: "release",
			haveFn: func(ctx context.Context, le lock.Lease) error {
				return le.Release(ctx)
			},
			wantSpans: []record.Span{
				acquire,
				{
					Name:        spanRelease,
					SpanContext: spanContext(1, 3),
					Parent:      spanContext(1, 1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  nameAttrs,
				},
				root,
			},
		},
		{
			name: "keep alive",
			haveFn: func(ctx context.Context, le lock.Lease) error {
				return le.KeepAlive(ctx, time.Now().Add(time.Minute))
			},
			wantSpans: []record.Span{
				acquire,
				{
					Name:        spanKeepAlive,
					SpanContext: spanContext(1, 3),
					Parent:      spanContext(1, 1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  nameAttrs,
				},
				root,
			},
		},
		{
			name: "keep alive with a deadline in the past",
			haveFn: func(ctx context.Context, le lock.Lease) error {
				return le.KeepAlive(ctx, time.Now().Add(-time.Second))
			},
			wantErr: lock.ErrPastTime,
			wantSpans: []record.Span{
				acquire,
				{
					Name:        spanKeepAlive,
					SpanContext: spanContext(1, 3),
					Parent:      spanContext(1, 1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  nameAttrs,
					Events: []record.Event{
						errorEvent(lock.ErrPastTime, "*opaque.opaqueError"),
					},
					Status: errorStatus(lock.ErrPastTime),
				},
				root,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				c      = tracingtest.NewCollector()
				tracer = newTracer(c)
				lm     = WrapLockManager(&local.LockManager{}, tracer)
			)

			ctx, span := tracer.Start(context.Background(), "root")

			le, err := lm.Lock("foo").Acquire(
				ctx,
				lock.AcquireOptions{Deadline: time.Now().Add(10 * time.Second)},
			)

			require.NoError(t, err)

			err = tt.haveFn(ctx, le)

			span.End()
			le.Release(context.Background()) //nolint:errcheck

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}
