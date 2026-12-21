package executor

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors"
	"github.com/upfluence/errors/errtest"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
	"github.com/upfluence/pkg/v2/lock"
	"github.com/upfluence/pkg/v2/lock/local"
)

func TestExecute(t *testing.T) {
	var (
		i  int64
		lm local.LockManager

		err = NewExecutor(
			lm.Lock("foo"),
			func(context.Context) error {
				atomic.AddInt64(&i, 1)
				return nil
			},
		).Execute(context.Background())
	)

	assert.Nil(t, err)
	assert.Equal(t, int64(1), i)
}

type lostLock struct{}

func (lostLock) String() string { return "foo" }

func (lostLock) Acquire(context.Context, lock.AcquireOptions) (lock.Lease, error) {
	donec := make(chan struct{})

	close(donec)

	return &lostLease{donec: donec}, nil
}

type lostLease struct {
	donec chan struct{}
}

func (*lostLease) Release(context.Context) error              { return nil }
func (*lostLease) KeepAlive(context.Context, time.Time) error { return nil }
func (*lostLease) Err() error                                 { return lock.ErrLeaseNotFound }
func (*lostLease) Deadline() time.Time                        { return time.Time{} }

func (l *lostLease) Done() <-chan struct{} { return l.donec }

func freeLock(*testing.T) lock.Lock {
	var lm local.LockManager

	return lm.Lock("foo")
}

func heldLock(t *testing.T) lock.Lock {
	var lm local.LockManager

	le, err := lm.Lock("foo").Acquire(
		context.Background(),
		lock.AcquireOptions{Deadline: time.Now().Add(10 * time.Second)},
	)

	require.NoError(t, err)

	t.Cleanup(func() { assert.NoError(t, le.Release(context.Background())) })

	return lm.Lock("foo")
}

func TestExecuteTracing(t *testing.T) {
	var (
		errTask = errors.New("task failed")

		executeSpan = func(acquired bool, opts ...spantest.SpanOption) record.Span {
			return spantest.Span(
				spanExecute,
				spantest.SpanContext(1, 1),
				append(
					[]spantest.SpanOption{
						spantest.WithAttributes(
							record.String("lock.name", "foo"),
							record.Bool("lock.acquired", acquired),
						),
					},
					opts...,
				)...,
			)
		}
		taskSpan = spantest.Span(
			"task",
			spantest.SpanContext(1, 2),
			spantest.WithParent(spantest.SpanContext(1, 1)),
		)
	)

	for _, tt := range []struct {
		name string

		haveOpts []ExecutorOption
		haveLock func(*testing.T) lock.Lock
		haveTask Task

		assertErr errtest.ErrorAssertion
		wantSpans []record.Span
	}{
		{
			name:      "task succeeds",
			haveLock:  freeLock,
			haveTask:  func(context.Context) error { return nil },
			assertErr: errtest.NoError(),
			wantSpans: []record.Span{executeSpan(true), taskSpan},
		},
		{
			name:      "task fails",
			haveLock:  freeLock,
			haveTask:  func(context.Context) error { return errTask },
			assertErr: errtest.ErrorEqual(errTask),
			wantSpans: []record.Span{
				executeSpan(true, spantest.WithError(errTask)),
				taskSpan,
			},
		},
		{
			name:      "no wait, already acquired",
			haveOpts:  []ExecutorOption{WithNoWait(true)},
			haveLock:  heldLock,
			assertErr: errtest.ErrorEqual(lock.ErrAlreadyAcquired),
			wantSpans: []record.Span{executeSpan(false)},
		},
		{
			name:     "lease lost while the task runs",
			haveOpts: []ExecutorOption{WithRenewInterval(time.Hour)},
			haveLock: func(*testing.T) lock.Lock { return lostLock{} },
			haveTask: func(ctx context.Context) error {
				<-ctx.Done()

				return ctx.Err()
			},
			assertErr: errtest.ErrorEqual(context.Canceled),
			wantSpans: []record.Span{
				executeSpan(
					true,
					spantest.WithEvents(spantest.Event("lock.lost")),
					spantest.WithError(context.Canceled),
				),
				taskSpan,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := spantest.NewRecorder()

			err := NewExecutor(
				tt.haveLock(t),
				func(ctx context.Context) error {
					_, span := r.Tracer.Start(ctx, "task")
					defer span.End()

					return tt.haveTask(ctx)
				},
				append(tt.haveOpts, WithTracer(r.Tracer))...,
			).Execute(context.Background())

			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}
