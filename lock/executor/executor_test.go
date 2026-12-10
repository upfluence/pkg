package executor

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"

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

func TestExecuteTracing(t *testing.T) {
	var (
		t0      = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
		errTask = errors.New("task failed")

		sc = func(span uint64) record.SpanContext {
			return record.SpanContext{
				TraceID:    tracingtest.TraceID(1),
				SpanID:     tracingtest.SpanID(span),
				TraceFlags: record.FlagsSampled,
			}
		}
		attrs = func(acquired bool) []record.Attribute {
			return []record.Attribute{
				record.String("lock.name", "foo"),
				record.Bool("lock.acquired", acquired),
			}
		}
		errorEvent = func(err error, typ string) record.Event {
			return record.Event{
				Name: "exception",
				Time: t0,
				Attributes: []record.Attribute{
					record.String("exception.message", err.Error()),
					record.String("exception.type", typ),
				},
			}
		}
		errorStatus = func(err error) record.Status {
			return record.Status{
				Code:        record.StatusError,
				Description: err.Error(),
			}
		}
		taskSpan = record.Span{
			Name:        "task",
			SpanContext: sc(2),
			Parent:      sc(1),
			StartTime:   t0,
			EndTime:     t0,
		}
	)

	for _, tt := range []struct {
		name string

		haveOpts []ExecutorOption
		haveHeld bool
		haveTask func(context.Context) error

		wantErr   error
		wantSpans []record.Span
	}{
		{
			name:     "task succeeds",
			haveTask: func(context.Context) error { return nil },
			wantSpans: []record.Span{
				{
					Name:        spanExecute,
					SpanContext: sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  attrs(true),
				},
				taskSpan,
			},
		},
		{
			name:     "task fails",
			haveTask: func(context.Context) error { return errTask },
			wantErr:  errTask,
			wantSpans: []record.Span{
				{
					Name:        spanExecute,
					SpanContext: sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  attrs(true),
					Events: []record.Event{
						errorEvent(errTask, "*opaque.opaqueError"),
					},
					Status: errorStatus(errTask),
				},
				taskSpan,
			},
		},
		{
			name:     "no wait, already acquired",
			haveOpts: []ExecutorOption{WithNoWait(true)},
			haveHeld: true,
			wantErr:  lock.ErrAlreadyAcquired,
			wantSpans: []record.Span{
				{
					Name:        spanExecute,
					SpanContext: sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  attrs(false),
				},
			},
		},
		{
			name: "lease lost while the task runs",
			haveOpts: []ExecutorOption{
				WithLockDuration(50 * time.Millisecond),
				WithRenewInterval(time.Hour),
			},
			haveTask: func(ctx context.Context) error {
				<-ctx.Done()

				return ctx.Err()
			},
			wantErr: context.Canceled,
			wantSpans: []record.Span{
				{
					Name:        spanExecute,
					SpanContext: sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  attrs(true),
					Events: []record.Event{
						{Name: "lock.lost", Time: t0},
						errorEvent(context.Canceled, "*errors.errorString"),
					},
					Status: errorStatus(context.Canceled),
				},
				taskSpan,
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

				ctx = context.Background()
				lm  local.LockManager
			)

			if tt.haveHeld {
				le, err := lm.Lock("foo").Acquire(
					ctx,
					lock.AcquireOptions{Deadline: time.Now().Add(10 * time.Second)},
				)

				require.NoError(t, err)

				defer le.Release(ctx) //nolint:errcheck
			}

			err := NewExecutor(
				lm.Lock("foo"),
				func(ctx context.Context) error {
					_, span := tracer.Start(ctx, "task")
					defer span.End()

					return tt.haveTask(ctx)
				},
				append(tt.haveOpts, WithTracer(tracer))...,
			).Execute(ctx)

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}
