package cache

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors"
	"github.com/upfluence/errors/errtest"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/cache/policy/size"
	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
)

type staticFetcher[K, V any] struct {
	fn func(context.Context, K) (V, error)
}

func (sf *staticFetcher[K, V]) Fetch(ctx context.Context, k K) (V, error) {
	return sf.fn(ctx, k)
}

func TestWrapFetcher(t *testing.T) {
	store := map[string]string{
		"foo":  "bar",
		"baz":  "qux",
		"quux": "corge",
	}

	evictC := make(chan string, 1)

	fetcher := WrapFetcher[string, string](
		&staticFetcher[string, string]{
			fn: func(_ context.Context, k string) (string, error) {
				return store[k], nil
			},
		},
		WithEvictionPolicy[string, string](
			&evictSpy[string, string]{
				Cache:   NewStringCache[string](),
				onEvict: func(k string) { evictC <- k },
			},
			size.NewLRUPolicy[string](2),
		),
	)

	ctx := context.Background()

	// First fetch populates the cache.
	v, err := fetcher.Fetch(ctx, "foo")

	require.NoError(t, err)
	assert.Equal(t, "bar", v)

	// Mutate the backing store; cached value must be returned.
	store["foo"] = "buz"

	v, err = fetcher.Fetch(ctx, "foo")

	require.NoError(t, err)
	assert.Equal(t, "bar", v)

	// Fill the cache with two other keys so "foo" gets evicted (LRU cap 2).
	_, err = fetcher.Fetch(ctx, "baz")

	require.NoError(t, err)

	_, err = fetcher.Fetch(ctx, "quux")

	require.NoError(t, err)

	// Wait for the async eviction of "foo" to complete.
	got := <-evictC

	assert.Equal(t, "foo", got)

	// Now "foo" is evicted; the next fetch hits the backing store.
	v, err = fetcher.Fetch(ctx, "foo")

	require.NoError(t, err)
	assert.Equal(t, "buz", v)
}

var errFetch = errors.New("fetch failed")

// wrappedErr is the type of the errors wrapped by the fetchers.
const wrappedErr = "*stacktrace.withFrame"

func fetchSpan(sc, parent record.SpanContext, attrs ...record.Attribute) record.Span {
	return spantest.Span(
		spanFetch,
		sc,
		spantest.WithParent(parent),
		spantest.WithAttributes(attrs...),
	)
}

func nextSpan(sc, parent record.SpanContext) record.Span {
	return spantest.Span("next", sc, spantest.WithParent(parent))
}

func tracedFetcher(t tracing.Tracer, err error) Fetcher[string, string] {
	return &staticFetcher[string, string]{
		fn: func(ctx context.Context, _ string) (string, error) {
			_, span := t.Start(ctx, "next")
			defer span.End()

			return "bar", err
		},
	}
}

func emptyCache(*testing.T) Cache[string, string] {
	return NewStringCache[string]()
}

func cachedFoo(t *testing.T) Cache[string, string] {
	c := NewStringCache[string]()

	require.NoError(t, c.Set("foo", "bar"))

	return c
}

func TestWrapFetcherTracing(t *testing.T) {
	for _, tt := range []struct {
		name string

		haveOpts     []FetcherOption
		haveCache    func(*testing.T) Cache[string, string]
		haveContext  spantest.ContextFunc
		haveFetchErr error

		want      string
		assertErr errtest.ErrorAssertion
		wantSpans []record.Span
	}{
		{
			name:        "hit",
			haveCache:   cachedFoo,
			haveContext: spantest.ParentSpan,
			want:        "bar",
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				fetchSpan(
					spantest.SpanContext(1, 2),
					spantest.SpanContext(1, 1),
					record.Bool("cache.hit", true),
				),
				spantest.Root(),
			},
		},
		{
			name:        "miss",
			haveCache:   emptyCache,
			haveContext: spantest.ParentSpan,
			want:        "bar",
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				fetchSpan(
					spantest.SpanContext(1, 2),
					spantest.SpanContext(1, 1),
					record.Bool("cache.hit", false),
					record.Bool("cache.shared", false),
				),
				nextSpan(spantest.SpanContext(1, 3), spantest.SpanContext(1, 2)),
				spantest.Root(),
			},
		},
		{
			name:         "fetch fails",
			haveCache:    emptyCache,
			haveContext:  spantest.ParentSpan,
			haveFetchErr: errFetch,
			assertErr:    errtest.ErrorCause(errFetch),
			wantSpans: []record.Span{
				spantest.Span(
					spanFetch,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithAttributes(
						record.Bool("cache.hit", false),
						record.Bool("cache.shared", false),
					),
					spantest.WithException(
						"singleflight: fetch: fetch failed",
						wrappedErr,
					),
				),
				nextSpan(spantest.SpanContext(1, 3), spantest.SpanContext(1, 2)),
				spantest.Root(),
			},
		},
		{
			name:        "no parent span",
			haveCache:   emptyCache,
			haveContext: spantest.NoParentSpan,
			want:        "bar",
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span("next", spantest.SpanContext(1, 1)),
			},
		},
		{
			name:        "no parent span with root spans",
			haveOpts:    []FetcherOption{WithTracingRootSpans()},
			haveCache:   emptyCache,
			haveContext: spantest.NoParentSpan,
			want:        "bar",
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				fetchSpan(
					spantest.SpanContext(1, 1),
					record.SpanContext{},
					record.Bool("cache.hit", false),
					record.Bool("cache.shared", false),
				),
				nextSpan(spantest.SpanContext(1, 2), spantest.SpanContext(1, 1)),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r         = spantest.NewRecorder()
				ctx, span = tt.haveContext(r.Tracer)
				fetcher   = WrapFetcher(
					tracedFetcher(r.Tracer, tt.haveFetchErr),
					tt.haveCache(t),
					append(tt.haveOpts, WithTracer(r.Tracer))...,
				)
			)

			v, err := fetcher.Fetch(ctx, "foo")

			span.End()

			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.want, v)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}

func TestWrapFetcherTracingShared(t *testing.T) {
	var (
		r           = spantest.NewRecorder()
		tr, joinedc = spantest.NotifyEvent(r.Tracer, "singleflight.join")
		wg          sync.WaitGroup

		startedc = make(chan struct{})
		releasec = make(chan struct{})

		fetcher = WrapFetcher(
			&staticFetcher[string, string]{
				fn: func(ctx context.Context, _ string) (string, error) {
					_, span := r.Tracer.Start(ctx, "next")
					defer span.End()

					close(startedc)
					<-releasec

					return "bar", nil
				},
			},
			NewStringCache[string](),
			WithTracer(tr),
		)

		vs   [2]string
		errs [2]error

		fetch = func(i int, name string) {
			defer wg.Done()

			ctx, span := r.Tracer.Start(context.Background(), name)
			defer span.End()

			vs[i], errs[i] = fetcher.Fetch(ctx, "foo")
		}
	)

	wg.Add(2)

	go fetch(0, "leader")

	<-startedc

	go fetch(1, "follower")

	<-joinedc
	close(releasec)
	wg.Wait()

	assert.Equal(t, [2]error{}, errs)
	assert.Equal(t, [2]string{"bar", "bar"}, vs)
	assert.Equal(
		t,
		[]record.Span{
			fetchSpan(
				spantest.SpanContext(1, 2),
				spantest.SpanContext(1, 1),
				record.Bool("cache.hit", false),
				record.Bool("cache.shared", false),
			),
			spantest.Span(
				spanFetch,
				spantest.SpanContext(2, 5),
				spantest.WithParent(spantest.SpanContext(2, 4)),
				spantest.WithAttributes(
					record.Bool("cache.hit", false),
					record.Bool("cache.shared", true),
				),
				spantest.WithEvents(
					spantest.Event(
						"singleflight.join",
						record.String(
							"singleflight.leader.trace_id",
							spantest.SpanContext(1, 2).TraceID.String(),
						),
						record.String(
							"singleflight.leader.span_id",
							spantest.SpanContext(1, 2).SpanID.String(),
						),
					),
				),
			),
			spantest.Span("follower", spantest.SpanContext(2, 4)),
			spantest.Span("leader", spantest.SpanContext(1, 1)),
			nextSpan(spantest.SpanContext(1, 3), spantest.SpanContext(1, 2)),
		},
		r.Spans(),
	)
}
