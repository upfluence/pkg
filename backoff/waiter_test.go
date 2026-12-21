package backoff

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
)

func TestWaiterCanceled(t *testing.T) {
	err := NewWaiter(
		LimitStrategy(
			StrategyFn(func(int) time.Duration { return time.Second }),
			0,
		),
	).Wait(context.Background())

	assert.Equal(t, ErrCanceled, err)
}

func TestWaiterContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := NewWaiter(
		StrategyFn(func(int) time.Duration { return time.Second }),
	).Wait(ctx)

	assert.Equal(t, context.Canceled, err)
}

func waitN(ctx context.Context, w *Waiter, n int) []error {
	errs := make([]error, n)

	for i := range errs {
		errs[i] = w.Wait(ctx)
	}

	return errs
}

func TestWaiterTracing(t *testing.T) {
	waitEvent := func(attempt int, delay int64) record.Event {
		return spantest.Event(
			"backoff.wait",
			record.Int("backoff.attempt", attempt),
			record.Int64("backoff.delay_ms", delay),
		)
	}

	for _, tt := range []struct {
		name string

		haveStrategy Strategy
		haveContext  spantest.ContextFunc
		haveCalls    int

		wantErrs  []error
		wantSpans []record.Span
	}{
		{
			name: "waits then gives up",
			haveStrategy: LimitStrategy(
				StrategyFn(func(i int) time.Duration {
					return time.Duration(i) * time.Millisecond
				}),
				3,
			),
			haveContext: spantest.ParentSpan,
			haveCalls:   3,
			wantErrs:    []error{nil, nil, ErrCanceled},
			wantSpans: []record.Span{
				spantest.Root(
					spantest.WithEvents(
						waitEvent(1, 1),
						waitEvent(2, 2),
						spantest.Event(
							"backoff.canceled",
							record.Int("backoff.attempt", 3),
						),
					),
				),
			},
		},
		{
			name: "context canceled while waiting",
			haveStrategy: StrategyFn(func(int) time.Duration {
				return time.Second
			}),
			haveContext: spantest.Canceled(spantest.ParentSpan),
			haveCalls:   1,
			wantErrs:    []error{context.Canceled},
			wantSpans: []record.Span{
				spantest.Root(spantest.WithEvents(waitEvent(1, 1000))),
			},
		},
		{
			name: "no parent span",
			haveStrategy: StrategyFn(func(int) time.Duration {
				return time.Millisecond
			}),
			haveContext: spantest.NoParentSpan,
			haveCalls:   1,
			wantErrs:    []error{nil},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := spantest.NewRecorder()
			ctx, span := tt.haveContext(r.Tracer)

			errs := waitN(ctx, NewWaiter(tt.haveStrategy), tt.haveCalls)

			span.End()

			assert.Equal(t, tt.wantErrs, errs)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}
