package cache

import (
	"context"

	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil"
	"github.com/upfluence/pkg/v2/syncutil"
)

const (
	spanFetch      = "cache.fetch"
	spanMultiFetch = "cache.multi_fetch"

	attrHit    = "cache.hit"
	attrShared = "cache.shared"
	attrKeys   = "cache.keys"
	attrHits   = "cache.hits"
	attrMisses = "cache.misses"
)

type fetcherOptions struct {
	tracer    tracing.Tracer
	rootSpans bool
}

func newFetcherOptions(opts []FetcherOption) fetcherOptions {
	var o = fetcherOptions{tracer: tracing.NoopTracer}

	for _, opt := range opts {
		opt(&o)
	}

	return o
}

func (o fetcherOptions) startSpan(ctx context.Context, name string) (context.Context, tracing.Span) {
	return tracingutil.StartSpan(ctx, o.tracer, o.rootSpans, name)
}

// FetcherOption configures WrapFetcher and WrapMultiFetcher.
type FetcherOption func(*fetcherOptions)

// WithTracer creates a span around each fetch: cache.fetch, with cache.hit
// and, on a miss, cache.shared when the value was fetched by a concurrent
// call; or cache.multi_fetch, with cache.keys, cache.hits and cache.misses.
// On a miss, the spans of the wrapped fetcher are children of the span of
// the call fetching the value.
//
// The spans are only created when the context carries a parent span, see
// WithTracingRootSpans.
func WithTracer(t tracing.Tracer) FetcherOption {
	return func(o *fetcherOptions) { o.tracer = t }
}

// WithTracingRootSpans makes the fetchers create spans even when the context
// carries no parent span. By default those calls are not traced, so that
// background work does not create a trace per fetch.
func WithTracingRootSpans() FetcherOption {
	return func(o *fetcherOptions) { o.rootSpans = true }
}

type Fetcher[K, V any] interface {
	Fetch(context.Context, K) (V, error)
}

type fetcher[K comparable, V any] struct {
	next  Fetcher[K, V]
	cache Cache[K, V]
	sf    syncutil.KeyedSingleflight[K, V]
	opts  fetcherOptions
}

func WrapFetcher[K comparable, V any](f Fetcher[K, V], c Cache[K, V], opts ...FetcherOption) Fetcher[K, V] {
	return &fetcher[K, V]{next: f, cache: c, opts: newFetcherOptions(opts)}
}

func (cf *fetcher[K, V]) Fetch(ctx context.Context, k K) (V, error) {
	ctx, span := cf.opts.startSpan(ctx, spanFetch)

	v, err := cf.fetchCached(ctx, span, k)

	tracingutil.EndSpan(span, err)

	return v, err
}

func (cf *fetcher[K, V]) fetchCached(ctx context.Context, span tracing.Span, k K) (V, error) {
	v, ok, err := cf.cache.Get(k)

	if err != nil {
		return v, errors.Wrap(err, "cache get")
	}

	if span.IsRecording() {
		span.SetAttributes(record.Bool(attrHit, ok))
	}

	if ok {
		return v, nil
	}

	leader, v, err := syncutil.DoOne(ctx, &cf.sf, k, func(ctx context.Context) (V, error) {
		return cf.fetch(ctx, k)
	})

	if span.IsRecording() {
		span.SetAttributes(record.Bool(attrShared, !leader))
	}

	if err != nil {
		return v, errors.Wrap(err, "singleflight")
	}

	return v, nil
}

func (cf *fetcher[K, V]) fetch(ctx context.Context, k K) (V, error) {
	v, ok, err := cf.cache.Get(k)

	if err != nil {
		return v, errors.Wrap(err, "cache get")
	}

	if ok {
		return v, nil
	}

	v, err = cf.next.Fetch(ctx, k)

	if err != nil {
		return v, errors.Wrap(err, "fetch")
	}

	cf.cache.Set(k, v) //nolint:errcheck

	return v, nil
}
