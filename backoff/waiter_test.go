package backoff

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"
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

func TestWaiterTracing(t *testing.T) {
	var (
		t0 = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)

		waitEvent = func(attempt int, delay int64) record.Event {
			return record.Event{
				Name: "backoff.wait",
				Time: t0,
				Attributes: []record.Attribute{
					record.Int("backoff.attempt", attempt),
					record.Int64("backoff.delay_ms", delay),
				},
			}
		}
	)

	for _, tt := range []struct {
		name string

		haveStrategy Strategy
		haveCalls    int
		haveCanceled bool

		wantErrs   []error
		wantEvents []record.Event
	}{
		{
			name: "waits then gives up",
			haveStrategy: LimitStrategy(
				StrategyFn(func(i int) time.Duration {
					return time.Duration(i) * time.Millisecond
				}),
				3,
			),
			haveCalls: 3,
			wantErrs:  []error{nil, nil, ErrCanceled},
			wantEvents: []record.Event{
				waitEvent(1, 1),
				waitEvent(2, 2),
				{
					Name:       "backoff.canceled",
					Time:       t0,
					Attributes: []record.Attribute{record.Int("backoff.attempt", 3)},
				},
			},
		},
		{
			name: "context canceled while waiting",
			haveStrategy: StrategyFn(func(int) time.Duration {
				return time.Second
			}),
			haveCalls:    1,
			haveCanceled: true,
			wantErrs:     []error{context.Canceled},
			wantEvents:   []record.Event{waitEvent(1, 1000)},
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

				w    = NewWaiter(tt.haveStrategy)
				errs []error
			)

			ctx, span := tracer.Start(context.Background(), "retry")

			if tt.haveCanceled {
				var cancel context.CancelFunc

				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}

			for range tt.haveCalls {
				errs = append(errs, w.Wait(ctx))
			}

			span.End()

			assert.Equal(t, tt.wantErrs, errs)
			assert.Equal(
				t,
				[]record.Span{
					{
						Name: "retry",
						SpanContext: record.SpanContext{
							TraceID:    tracingtest.TraceID(1),
							SpanID:     tracingtest.SpanID(1),
							TraceFlags: record.FlagsSampled,
						},
						StartTime: t0,
						EndTime:   t0,
						Events:    tt.wantEvents,
					},
				},
				c.Spans(),
			)
		})
	}
}
