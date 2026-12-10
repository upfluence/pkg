package tracing

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"
)

var (
	t0 = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)

	errGet    = errors.New("get failed")
	opaqueErr = "*opaque.opaqueError"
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

func newTracer(c *tracingtest.Collector, clk *tracingtest.Clock) tracing.Tracer {
	return tracing.NewTracer(
		tracing.WithCollector(c),
		tracing.WithIDGenerator(tracingtest.NewIDGenerator()),
		tracing.WithClock(clk),
	)
}

func spanContext(span uint64) record.SpanContext {
	return record.SpanContext{
		TraceID:    tracingtest.TraceID(1),
		SpanID:     tracingtest.SpanID(span),
		TraceFlags: record.FlagsSampled,
	}
}

func errorEvent(err error, typ string, at time.Time) record.Event {
	return record.Event{
		Name: "exception",
		Time: at,
		Attributes: []record.Attribute{
			record.String("exception.message", err.Error()),
			record.String("exception.type", typ),
		},
	}
}

func TestWrapPool(t *testing.T) {
	var (
		t1   = t0.Add(time.Millisecond)
		root = record.Span{
			Name:        "root",
			SpanContext: spanContext(1),
			StartTime:   t0,
			EndTime:     t1,
		}
	)

	for _, tt := range []struct {
		name string

		haveGetErr error
		haveParent bool
		haveOpts   []Option

		wantErr   error
		wantSpans []record.Span
	}{
		{
			name:       "get succeeds",
			haveParent: true,
			haveOpts: []Option{
				WithAttributes(record.String("pool.name", "redis")),
			},
			wantSpans: []record.Span{
				{
					Name:        spanGet,
					SpanContext: spanContext(2),
					Parent:      spanContext(1),
					StartTime:   t0,
					EndTime:     t1,
					Attributes: []record.Attribute{
						record.String("pool.name", "redis"),
					},
				},
				root,
			},
		},
		{
			name:       "get fails",
			haveGetErr: errGet,
			haveParent: true,
			wantErr:    errGet,
			wantSpans: []record.Span{
				{
					Name:        spanGet,
					SpanContext: spanContext(2),
					Parent:      spanContext(1),
					StartTime:   t0,
					EndTime:     t1,
					Events:      []record.Event{errorEvent(errGet, opaqueErr, t1)},
					Status: record.Status{
						Code:        record.StatusError,
						Description: "get failed",
					},
				},
				root,
			},
		},
		{
			name: "no parent span",
		},
		{
			name:     "no parent span with root spans",
			haveOpts: []Option{WithRootSpans()},
			wantSpans: []record.Span{
				{
					Name:        spanGet,
					SpanContext: spanContext(1),
					StartTime:   t0,
					EndTime:     t1,
				},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				c      = tracingtest.NewCollector()
				clk    = tracingtest.NewClock(t0)
				tracer = newTracer(c, clk)
				ctx    = context.Background()
				span   = tracing.NoopSpan

				p = WrapPool(
					&fakePool{clock: clk, getErr: tt.haveGetErr},
					tracer,
					tt.haveOpts...,
				)
			)

			if tt.haveParent {
				ctx, span = tracer.Start(ctx, "root")
			}

			_, err := p.Get(ctx)

			span.End()

			assert.Equal(t, tt.wantErr, err)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}
