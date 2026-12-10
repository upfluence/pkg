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

	"github.com/upfluence/pkg/v2/discovery/balancer"
	"github.com/upfluence/pkg/v2/discovery/resolver/static"
)

var (
	t0 = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)

	root = testSpan("root", spanContext(1), record.SpanContext{})
)

type fakeBalancer struct {
	openErr error
	getErr  error
}

func (*fakeBalancer) IsOpen() bool { return true }
func (*fakeBalancer) Close() error { return nil }

func (fb *fakeBalancer) Open(context.Context) error { return fb.openErr }

func (fb *fakeBalancer) Get(context.Context, balancer.GetOptions) (static.Peer, func(error), error) {
	if fb.getErr != nil {
		return "", nil, fb.getErr
	}

	return "10.0.0.1:80", func(error) {}, nil
}

type fakeBuilder struct{}

func (fakeBuilder) Build(string) balancer.Balancer[static.Peer] {
	return &fakeBalancer{}
}

func newTracer() (tracing.Tracer, *tracingtest.Collector) {
	c := tracingtest.NewCollector()

	return tracing.NewTracer(
		tracing.WithCollector(c),
		tracing.WithIDGenerator(tracingtest.NewIDGenerator()),
		tracing.WithClock(tracingtest.NewClock(t0)),
	), c
}

func spanContext(span uint64) record.SpanContext {
	return record.SpanContext{
		TraceID:    tracingtest.TraceID(1),
		SpanID:     tracingtest.SpanID(span),
		TraceFlags: record.FlagsSampled,
	}
}

func testSpan(name string, sc, parent record.SpanContext, attrs ...record.Attribute) record.Span {
	return record.Span{
		Name:        name,
		SpanContext: sc,
		Parent:      parent,
		StartTime:   t0,
		EndTime:     t0,
		Attributes:  attrs,
	}
}

func withError(s record.Span, err error) record.Span {
	s.Events = []record.Event{
		{
			Name: "exception",
			Time: t0,
			Attributes: []record.Attribute{
				record.String("exception.message", err.Error()),
				record.String("exception.type", "*opaque.opaqueError"),
			},
		},
	}
	s.Status = record.Status{Code: record.StatusError, Description: err.Error()}

	return s
}

func TestWrapBalancerGet(t *testing.T) {
	for _, tt := range []struct {
		name string

		haveOpts     []Option
		haveGet      balancer.GetOptions
		haveErr      error
		haveNoParent bool

		wantSpans []record.Span
	}{
		{
			name: "peer picked",
			haveOpts: []Option{
				WithAttributes(record.String("service", "foo")),
			},
			wantSpans: []record.Span{
				testSpan(
					spanGet,
					spanContext(2),
					spanContext(1),
					record.String("service", "foo"),
					record.Bool("balancer.no_wait", false),
					record.String("balancer.peer", "10.0.0.1:80"),
				),
				root,
			},
		},
		{
			name:    "no peer available",
			haveGet: balancer.GetOptions{NoWait: true},
			haveErr: balancer.ErrNoPeerAvailable,
			wantSpans: []record.Span{
				withError(
					testSpan(
						spanGet,
						spanContext(2),
						spanContext(1),
						record.Bool("balancer.no_wait", true),
					),
					balancer.ErrNoPeerAvailable,
				),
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
				testSpan(
					spanGet,
					spanContext(1),
					record.SpanContext{},
					record.Bool("balancer.no_wait", false),
					record.String("balancer.peer", "10.0.0.1:80"),
				),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				tracer, c = newTracer()
				ctx       = context.Background()
				span      = tracing.NoopSpan
				b         = WrapBalancer[static.Peer](
					&fakeBalancer{getErr: tt.haveErr},
					tracer,
					tt.haveOpts...,
				)
			)

			if !tt.haveNoParent {
				ctx, span = tracer.Start(ctx, "root")
			}

			_, _, err := b.Get(ctx, tt.haveGet)

			span.End()

			require.ErrorIs(t, err, tt.haveErr)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}

func TestWrapBalancerOpen(t *testing.T) {
	errOpen := errors.New("open failed")

	for _, tt := range []struct {
		name string

		haveErr error

		wantSpans []record.Span
	}{
		{
			name: "opened",
			wantSpans: []record.Span{
				testSpan(spanOpen, spanContext(2), spanContext(1)),
				root,
			},
		},
		{
			name:    "open fails",
			haveErr: errOpen,
			wantSpans: []record.Span{
				withError(
					testSpan(spanOpen, spanContext(2), spanContext(1)),
					errOpen,
				),
				root,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tracer, c := newTracer()
			ctx, span := tracer.Start(context.Background(), "root")

			err := WrapBalancer[static.Peer](
				&fakeBalancer{openErr: tt.haveErr},
				tracer,
			).Open(ctx)

			span.End()

			require.ErrorIs(t, err, tt.haveErr)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}

func TestWrapBuilder(t *testing.T) {
	var (
		tracer, c = newTracer()
		b         = WrapBuilder[static.Peer](
			fakeBuilder{},
			tracer,
			WithAttributes(record.String("service", "foo")),
		)
	)

	ctx, span := tracer.Start(context.Background(), "root")

	_, _, err := b.Build("bar").Get(ctx, balancer.GetOptions{})

	span.End()

	require.NoError(t, err)
	assert.Equal(
		t,
		[]record.Span{
			testSpan(
				spanGet,
				spanContext(2),
				spanContext(1),
				record.String("service", "foo"),
				record.String("balancer.target", "bar"),
				record.Bool("balancer.no_wait", false),
				record.String("balancer.peer", "10.0.0.1:80"),
			),
			root,
		},
		c.Spans(),
	)
}
