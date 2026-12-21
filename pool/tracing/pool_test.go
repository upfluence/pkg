package tracing

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/upfluence/errors"
	"github.com/upfluence/errors/errtest"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"

	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
)

var (
	t1 = spantest.T0.Add(time.Millisecond)
	t2 = t1.Add(time.Millisecond)

	errGet = errors.New("get failed")
)

type fakePool struct {
	clock *tracingtest.Clock

	getErr     error
	putErr     error
	discardErr error

	puts     []int
	discards []int
}

func (p *fakePool) Get(context.Context) (int, error) {
	p.clock.Advance(time.Millisecond)

	if p.getErr != nil {
		return 0, p.getErr
	}

	return 42, nil
}

func (p *fakePool) Put(v int) error {
	p.puts = append(p.puts, v)

	return p.putErr
}

func (p *fakePool) Discard(v int) error {
	p.discards = append(p.discards, v)

	return p.discardErr
}

func (p *fakePool) Close() error { return nil }

func TestWrapPool(t *testing.T) {
	for _, tt := range []struct {
		name string

		haveOpts    []Option
		haveContext spantest.ContextFunc
		haveGetErr  error

		want      int
		assertErr errtest.ErrorAssertion
		wantSpans []record.Span
	}{
		{
			name: "get succeeds",
			haveOpts: []Option{
				WithAttributes(record.String("pool.name", "redis")),
			},
			haveContext: spantest.ParentSpan,
			want:        42,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					spanGet,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithTimes(spantest.T0, t1),
					spantest.WithAttributes(record.String("pool.name", "redis")),
				),
				spantest.Root(spantest.WithTimes(spantest.T0, t1)),
			},
		},
		{
			name:        "get fails",
			haveContext: spantest.ParentSpan,
			haveGetErr:  errGet,
			assertErr:   errtest.ErrorEqual(errGet),
			wantSpans: []record.Span{
				spantest.Span(
					spanGet,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithTimes(spantest.T0, t1),
					spantest.WithError(errGet),
				),
				spantest.Root(spantest.WithTimes(spantest.T0, t1)),
			},
		},
		{
			name:        "no parent span",
			haveContext: spantest.NoParentSpan,
			want:        42,
			assertErr:   errtest.NoError(),
		},
		{
			name:        "no parent span with root spans",
			haveOpts:    []Option{WithRootSpans()},
			haveContext: spantest.NoParentSpan,
			want:        42,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					spanGet,
					spantest.SpanContext(1, 1),
					spantest.WithTimes(spantest.T0, t1),
				),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r         = spantest.NewRecorder()
				ctx, span = tt.haveContext(r.Tracer)

				p = WrapPool(
					&fakePool{clock: r.Clock, getErr: tt.haveGetErr},
					r.Tracer,
					tt.haveOpts...,
				)
			)

			v, err := p.Get(ctx)

			span.End()

			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.want, v)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}
