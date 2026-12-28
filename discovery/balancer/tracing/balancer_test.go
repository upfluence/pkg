package tracing

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors"
	"github.com/upfluence/errors/errtest"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/discovery/balancer"
	"github.com/upfluence/pkg/v2/discovery/resolver/static"
	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
)

const peerAddr = "10.0.0.1:80"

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

	return peerAddr, func(error) {}, nil
}

type fakeBuilder struct{}

func (fakeBuilder) Build(string) balancer.Balancer[static.Peer] {
	return &fakeBalancer{}
}

func childSpan(name string, opts ...spantest.SpanOption) record.Span {
	return spantest.Span(
		name,
		spantest.SpanContext(1, 2),
		append(
			[]spantest.SpanOption{spantest.WithParent(spantest.SpanContext(1, 1))},
			opts...,
		)...,
	)
}

func TestWrapBalancerGet(t *testing.T) {
	for _, tt := range []struct {
		name string

		haveOpts    []Option
		haveContext spantest.ContextFunc
		haveGet     balancer.GetOptions
		haveGetErr  error

		wantPeer  static.Peer
		wantDone  bool
		assertErr errtest.ErrorAssertion
		wantSpans []record.Span
	}{
		{
			name: "peer picked",
			haveOpts: []Option{
				WithAttributes(record.String("service", "foo")),
			},
			haveContext: spantest.ParentSpan,
			wantPeer:    peerAddr,
			wantDone:    true,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				childSpan(
					spanGet,
					spantest.WithAttributes(
						record.String("service", "foo"),
						record.Bool("balancer.no_wait", false),
						record.String("balancer.peer", peerAddr),
					),
				),
				spantest.Root(),
			},
		},
		{
			name:        "no peer available",
			haveContext: spantest.ParentSpan,
			haveGet:     balancer.GetOptions{NoWait: true},
			haveGetErr:  balancer.ErrNoPeerAvailable,
			assertErr:   errtest.ErrorEqual(balancer.ErrNoPeerAvailable),
			wantSpans: []record.Span{
				childSpan(
					spanGet,
					spantest.WithAttributes(record.Bool("balancer.no_wait", true)),
					spantest.WithError(balancer.ErrNoPeerAvailable),
				),
				spantest.Root(),
			},
		},
		{
			name:        "no parent span",
			haveContext: spantest.NoParentSpan,
			wantPeer:    peerAddr,
			wantDone:    true,
			assertErr:   errtest.NoError(),
		},
		{
			name:        "no parent span with root spans",
			haveOpts:    []Option{WithRootSpans()},
			haveContext: spantest.NoParentSpan,
			wantPeer:    peerAddr,
			wantDone:    true,
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					spanGet,
					spantest.SpanContext(1, 1),
					spantest.WithAttributes(
						record.Bool("balancer.no_wait", false),
						record.String("balancer.peer", peerAddr),
					),
				),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r         = spantest.NewRecorder()
				ctx, span = tt.haveContext(r.Tracer)
				b         = WrapBalancer[static.Peer](
					&fakeBalancer{getErr: tt.haveGetErr},
					r.Tracer,
					tt.haveOpts...,
				)
			)

			p, done, err := b.Get(ctx, tt.haveGet)

			span.End()

			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.wantPeer, p)
			assert.Equal(t, tt.wantDone, done != nil)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}

func TestWrapBalancerOpen(t *testing.T) {
	errOpen := errors.New("open failed")

	for _, tt := range []struct {
		name string

		haveOpenErr error

		assertErr errtest.ErrorAssertion
		wantSpans []record.Span
	}{
		{
			name:      "opened",
			assertErr: errtest.NoError(),
			wantSpans: []record.Span{childSpan(spanOpen), spantest.Root()},
		},
		{
			name:        "open fails",
			haveOpenErr: errOpen,
			assertErr:   errtest.ErrorEqual(errOpen),
			wantSpans: []record.Span{
				childSpan(spanOpen, spantest.WithError(errOpen)),
				spantest.Root(),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r         = spantest.NewRecorder()
				ctx, span = spantest.ParentSpan(r.Tracer)
			)

			err := WrapBalancer[static.Peer](
				&fakeBalancer{openErr: tt.haveOpenErr},
				r.Tracer,
			).Open(ctx)

			span.End()

			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}

func TestWrapBuilder(t *testing.T) {
	var (
		r         = spantest.NewRecorder()
		ctx, span = spantest.ParentSpan(r.Tracer)
		b         = WrapBuilder[static.Peer](
			fakeBuilder{},
			r.Tracer,
			WithAttributes(record.String("service", "foo")),
		)
	)

	p, done, err := b.Build("bar").Get(ctx, balancer.GetOptions{})

	span.End()

	require.NoError(t, err)
	assert.Equal(t, static.Peer(peerAddr), p)
	assert.NotNil(t, done)
	assert.Equal(
		t,
		[]record.Span{
			childSpan(
				spanGet,
				spantest.WithAttributes(
					record.String("service", "foo"),
					record.String("balancer.target", "bar"),
					record.Bool("balancer.no_wait", false),
					record.String("balancer.peer", peerAddr),
				),
			),
			spantest.Root(),
		},
		r.Spans(),
	)
}
