package tracing

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"

	"github.com/upfluence/pkg/v2/pool"
)

var (
	errPut     = errors.New("put failed")
	errDiscard = errors.New("discard failed")
	errFn      = errors.New("fn failed")

	combinedErr = "*stacktrace.withFrame"
)

func TestExecutor(t *testing.T) {
	var (
		t1 = t0.Add(time.Millisecond)
		t2 = t1.Add(time.Millisecond)

		parent = record.Span{
			Name:        "parent",
			SpanContext: spanContext(1),
			StartTime:   t0,
			EndTime:     t2,
		}
		fnSpan = record.Span{
			Name:        "fn",
			SpanContext: spanContext(3),
			Parent:      spanContext(2),
			StartTime:   t1,
			EndTime:     t2,
		}
	)

	for _, tt := range []struct {
		name string

		haveFnErr      error
		havePutErr     error
		haveDiscardErr error
		haveGetErr     error
		haveOpts       []Option

		wantErr      error
		wantPuts     []int
		wantDiscards []int
		wantSpans    []record.Span
	}{
		{
			name: "entity put back",
			haveOpts: []Option{
				WithAttributes(record.String("pool.name", "redis")),
			},
			wantPuts: []int{42},
			wantSpans: []record.Span{
				parent,
				{
					Name:        spanExecute,
					SpanContext: spanContext(2),
					Parent:      spanContext(1),
					StartTime:   t0,
					EndTime:     t2,
					Attributes: []record.Attribute{
						record.String("pool.name", "redis"),
						record.Bool("pool.discarded", false),
					},
				},
				fnSpan,
			},
		},
		{
			name:         "fn fails, entity discarded",
			haveFnErr:    errFn,
			wantErr:      errFn,
			wantDiscards: []int{42},
			wantSpans: []record.Span{
				parent,
				{
					Name:        spanExecute,
					SpanContext: spanContext(2),
					Parent:      spanContext(1),
					StartTime:   t0,
					EndTime:     t2,
					Attributes: []record.Attribute{
						record.Bool("pool.discarded", true),
					},
					Events: []record.Event{errorEvent(errFn, combinedErr, t2)},
					Status: record.Status{
						Code:        record.StatusError,
						Description: "fn failed",
					},
				},
				fnSpan,
			},
		},
		{
			name:       "put fails",
			havePutErr: errPut,
			wantErr:    errPut,
			wantPuts:   []int{42},
			wantSpans: []record.Span{
				parent,
				{
					Name:        spanExecute,
					SpanContext: spanContext(2),
					Parent:      spanContext(1),
					StartTime:   t0,
					EndTime:     t2,
					Attributes: []record.Attribute{
						record.Bool("pool.discarded", false),
					},
					Events: []record.Event{errorEvent(errPut, combinedErr, t2)},
					Status: record.Status{
						Code:        record.StatusError,
						Description: "put failed",
					},
				},
				fnSpan,
			},
		},
		{
			name:       "get fails",
			haveGetErr: errGet,
			wantErr:    errGet,
			wantSpans: []record.Span{
				{
					Name:        "parent",
					SpanContext: spanContext(1),
					StartTime:   t0,
					EndTime:     t1,
				},
				{
					Name:        spanExecute,
					SpanContext: spanContext(2),
					Parent:      spanContext(1),
					StartTime:   t0,
					EndTime:     t1,
					Attributes: []record.Attribute{
						record.Bool("pool.discarded", false),
					},
					Events: []record.Event{errorEvent(errGet, opaqueErr, t1)},
					Status: record.Status{
						Code:        record.StatusError,
						Description: "get failed",
					},
				},
			},
		},
		{
			name:           "discard fails with a custom should discard",
			haveDiscardErr: errDiscard,
			haveOpts: []Option{
				WithExecutorOptions(
					pool.WithShouldDiscard(func(error) bool { return true }),
				),
			},
			wantErr:      errDiscard,
			wantDiscards: []int{42},
			wantSpans: []record.Span{
				parent,
				{
					Name:        spanExecute,
					SpanContext: spanContext(2),
					Parent:      spanContext(1),
					StartTime:   t0,
					EndTime:     t2,
					Attributes: []record.Attribute{
						record.Bool("pool.discarded", true),
					},
					Events: []record.Event{errorEvent(errDiscard, combinedErr, t2)},
					Status: record.Status{
						Code:        record.StatusError,
						Description: "discard failed",
					},
				},
				fnSpan,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				c      = tracingtest.NewCollector()
				clk    = tracingtest.NewClock(t0)
				tracer = newTracer(c, clk)
				fp     = fakePool{
					clock:      clk,
					getErr:     tt.haveGetErr,
					putErr:     tt.havePutErr,
					discardErr: tt.haveDiscardErr,
				}
			)

			ctx, span := tracer.Start(context.Background(), "parent")

			err := Execute(
				ctx,
				&fp,
				tracer,
				func(ctx context.Context, _ int) error {
					_, span := tracer.Start(ctx, "fn")

					clk.Advance(time.Millisecond)
					span.End()

					return tt.haveFnErr
				},
				tt.haveOpts...,
			)

			span.End()

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.wantPuts, fp.puts)
			assert.Equal(t, tt.wantDiscards, fp.discards)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}

func TestExecutorNoopTracer(t *testing.T) {
	fp := fakePool{clock: tracingtest.NewClock(t0)}

	err := Execute(
		context.Background(),
		&fp,
		tracing.NoopTracer,
		func(context.Context, int) error { return errFn },
	)

	require.ErrorIs(t, err, errFn)
	assert.Equal(t, []int{42}, fp.discards)
}
