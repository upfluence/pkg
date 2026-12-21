// Package tracing traces the use of a balancer.Balancer with
// upfluence/tracing.
//
// Import it with an alias, e.g. balancertracing, since its name is the same
// as the one of github.com/upfluence/tracing.
package tracing

import (
	"context"
	"slices"

	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/discovery/balancer"
	"github.com/upfluence/pkg/v2/discovery/peer"
	"github.com/upfluence/pkg/v2/internal/tracingutil"
)

const (
	spanOpen = "balancer.open"
	spanGet  = "balancer.get"

	attrTarget = "balancer.target"
	attrNoWait = "balancer.no_wait"
	attrPeer   = "balancer.peer"
)

type options struct {
	tracingutil.Options
}

func newOptions(t tracing.Tracer, opts []Option) tracingutil.Options {
	var o = options{Options: tracingutil.Options{Tracer: t}}

	for _, opt := range opts {
		opt(&o)
	}

	return o.Options
}

// Option configures WrapBalancer and WrapBuilder.
type Option func(*options)

// WithAttributes adds attributes to every span.
func WithAttributes(attrs ...record.Attribute) Option {
	return func(o *options) { o.Attributes = append(o.Attributes, attrs...) }
}

// WithRootSpans makes the spans be created even when the context carries no
// parent span. By default those calls are not traced, so that background
// work does not create a single span trace per call.
func WithRootSpans() Option {
	return func(o *options) { o.RootSpans = true }
}

type tracedBalancer[T peer.Peer] struct {
	balancer.Balancer[T]

	tracing tracingutil.Options
}

// WrapBalancer returns a balancer creating a balancer.open span around Open
// and a balancer.get span around each Get. The get span lasts as long as
// the call waits for a peer, and tells the address of the peer picked.
func WrapBalancer[T peer.Peer](b balancer.Balancer[T], t tracing.Tracer, opts ...Option) balancer.Balancer[T] {
	return &tracedBalancer[T]{Balancer: b, tracing: newOptions(t, opts)}
}

func (b *tracedBalancer[T]) Open(ctx context.Context) error {
	ctx, span := b.tracing.StartSpan(ctx, spanOpen)

	err := b.Balancer.Open(ctx)

	tracingutil.EndSpan(span, err)

	return err //nolint:wrapcheck
}

func (b *tracedBalancer[T]) Get(ctx context.Context, opts balancer.GetOptions) (T, func(error), error) {
	ctx, span := b.tracing.StartSpan(ctx, spanGet)

	p, done, err := b.Balancer.Get(ctx, opts)

	if span.IsRecording() {
		span.SetAttributes(record.Bool(attrNoWait, opts.NoWait))

		if err == nil {
			span.SetAttributes(record.String(attrPeer, p.Addr()))
		}
	}

	tracingutil.EndSpan(span, err)

	return p, done, err //nolint:wrapcheck
}

type tracedBuilder[T peer.Peer] struct {
	b       balancer.Builder[T]
	tracing tracingutil.Options
}

// WrapBuilder returns a builder wrapping the balancers it builds with
// WrapBalancer, their spans carry the name they are built for as
// balancer.target. Give it to a balancer.Dialer to trace the dials.
func WrapBuilder[T peer.Peer](b balancer.Builder[T], t tracing.Tracer, opts ...Option) balancer.Builder[T] {
	return &tracedBuilder[T]{b: b, tracing: newOptions(t, opts)}
}

func (b *tracedBuilder[T]) Build(target string) balancer.Balancer[T] {
	o := b.tracing

	o.Attributes = append(
		slices.Clone(o.Attributes),
		record.String(attrTarget, target),
	)

	return &tracedBalancer[T]{Balancer: b.b.Build(target), tracing: o}
}
