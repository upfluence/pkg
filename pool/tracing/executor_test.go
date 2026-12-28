package tracing

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/upfluence/errors"
	"github.com/upfluence/errors/errtest"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
	"github.com/upfluence/pkg/v2/pool"
)

var (
	errPut     = errors.New("put failed")
	errDiscard = errors.New("discard failed")
	errFn      = errors.New("fn failed")
)

// combinedErr is the type of the errors combined by pool.Executor.
const combinedErr = "*stacktrace.withFrame"

func executeSpan(end time.Time, discarded bool, opts ...spantest.SpanOption) record.Span {
	return spantest.Span(
		spanExecute,
		spantest.SpanContext(1, 2),
		append(
			[]spantest.SpanOption{
				spantest.WithParent(spantest.SpanContext(1, 1)),
				spantest.WithTimes(spantest.T0, end),
				spantest.WithAttributes(record.Bool("pool.discarded", discarded)),
			},
			opts...,
		)...,
	)
}

func TestExecutor(t *testing.T) {
	var (
		root   = spantest.Root(spantest.WithTimes(spantest.T0, t2))
		fnSpan = spantest.Span(
			"fn",
			spantest.SpanContext(1, 3),
			spantest.WithParent(spantest.SpanContext(1, 2)),
			spantest.WithTimes(t1, t2),
		)
	)

	for _, tt := range []struct {
		name string

		haveOpts       []Option
		haveGetErr     error
		haveFnErr      error
		havePutErr     error
		haveDiscardErr error

		wantPuts     []int
		wantDiscards []int
		assertErr    errtest.ErrorAssertion
		wantSpans    []record.Span
	}{
		{
			name: "entity put back",
			haveOpts: []Option{
				WithAttributes(record.String("pool.name", "redis")),
			},
			wantPuts:  []int{42},
			assertErr: errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					spanExecute,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithTimes(spantest.T0, t2),
					spantest.WithAttributes(
						record.String("pool.name", "redis"),
						record.Bool("pool.discarded", false),
					),
				),
				root,
				fnSpan,
			},
		},
		{
			name:         "fn fails, entity discarded",
			haveFnErr:    errFn,
			wantDiscards: []int{42},
			assertErr:    errtest.ErrorCause(errFn),
			wantSpans: []record.Span{
				executeSpan(
					t2,
					true,
					spantest.WithException(errFn.Error(), combinedErr),
				),
				root,
				fnSpan,
			},
		},
		{
			name:       "put fails",
			havePutErr: errPut,
			wantPuts:   []int{42},
			assertErr:  errtest.ErrorCause(errPut),
			wantSpans: []record.Span{
				executeSpan(
					t2,
					false,
					spantest.WithException(errPut.Error(), combinedErr),
				),
				root,
				fnSpan,
			},
		},
		{
			name:       "get fails",
			haveGetErr: errGet,
			assertErr:  errtest.ErrorEqual(errGet),
			wantSpans: []record.Span{
				executeSpan(t1, false, spantest.WithError(errGet)),
				spantest.Root(spantest.WithTimes(spantest.T0, t1)),
			},
		},
		{
			name: "discard fails with a custom should discard",
			haveOpts: []Option{
				WithExecutorOptions(
					pool.WithShouldDiscard(func(error) bool { return true }),
				),
			},
			haveDiscardErr: errDiscard,
			wantDiscards:   []int{42},
			assertErr:      errtest.ErrorCause(errDiscard),
			wantSpans: []record.Span{
				executeSpan(
					t2,
					true,
					spantest.WithException(errDiscard.Error(), combinedErr),
				),
				root,
				fnSpan,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r         = spantest.NewRecorder()
				ctx, span = spantest.ParentSpan(r.Tracer)
				fp        = fakePool{
					clock:      r.Clock,
					getErr:     tt.haveGetErr,
					putErr:     tt.havePutErr,
					discardErr: tt.haveDiscardErr,
				}
			)

			err := Execute(
				ctx,
				&fp,
				r.Tracer,
				func(ctx context.Context, _ int) error {
					_, span := r.Tracer.Start(ctx, "fn")

					r.Clock.Advance(time.Millisecond)
					span.End()

					return tt.haveFnErr
				},
				tt.haveOpts...,
			)

			span.End()

			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.wantPuts, fp.puts)
			assert.Equal(t, tt.wantDiscards, fp.discards)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}

func TestExecutorNoopTracer(t *testing.T) {
	fp := fakePool{clock: spantest.NewRecorder().Clock}

	err := Execute(
		context.Background(),
		&fp,
		tracing.NoopTracer,
		func(context.Context, int) error { return errFn },
	)

	errtest.ErrorCause(errFn).Assert(t, err)
	assert.Equal(t, []int(nil), fp.puts)
	assert.Equal(t, []int{42}, fp.discards)
}
