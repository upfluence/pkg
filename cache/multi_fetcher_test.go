package cache

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors/errtest"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/cache/policy/size"
	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
)

type staticMultiFetcher[K comparable, V any] struct {
	fn func(context.Context, []K) (map[K]V, error)
}

func (sf *staticMultiFetcher[K, V]) Fetch(ctx context.Context, ks []K) (map[K]V, error) {
	return sf.fn(ctx, ks)
}

func TestWrapMultiFetcher(t *testing.T) {
	store := map[string]string{
		"foo":  "bar",
		"baz":  "qux",
		"quux": "corge",
	}

	evictC := make(chan string, 1)

	fetcher := WrapMultiFetcher[string, string](
		&staticMultiFetcher[string, string]{
			fn: func(_ context.Context, ks []string) (map[string]string, error) {
				res := make(map[string]string, len(ks))

				for _, k := range ks {
					if v, ok := store[k]; ok {
						res[k] = v
					}
				}

				return res, nil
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
	res, err := fetcher.Fetch(ctx, []string{"foo", "baz"})

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"foo": "bar", "baz": "qux"}, res)

	// Mutate the backing store; cached values must be returned.
	store["foo"] = "buz"
	store["baz"] = "changed"

	res, err = fetcher.Fetch(ctx, []string{"foo", "baz"})

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"foo": "bar", "baz": "qux"}, res)

	// Fetch a third key to evict "foo" (LRU cap 2, "baz" was just accessed).
	res, err = fetcher.Fetch(ctx, []string{"quux"})

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"quux": "corge"}, res)

	// Wait for the async eviction to complete.
	got := <-evictC

	assert.Equal(t, "foo", got)

	// "foo" is evicted; next fetch should hit the backing store.
	res, err = fetcher.Fetch(ctx, []string{"foo", "baz"})

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"foo": "buz", "baz": "qux"}, res)
}

func tracedMultiFetcher(t tracing.Tracer, err error) MultiFetcher[string, string] {
	return &staticMultiFetcher[string, string]{
		fn: func(ctx context.Context, ks []string) (map[string]string, error) {
			_, span := t.Start(ctx, "next")
			defer span.End()

			res := make(map[string]string, len(ks))

			for _, k := range ks {
				res[k] = k
			}

			return res, err
		},
	}
}

func TestWrapMultiFetcherTracing(t *testing.T) {
	multiFetchSpan := func(sc, parent record.SpanContext, keys, hits, misses int, opts ...spantest.SpanOption) record.Span {
		return spantest.Span(
			spanMultiFetch,
			sc,
			append(
				[]spantest.SpanOption{
					spantest.WithParent(parent),
					spantest.WithAttributes(
						record.Int("cache.keys", keys),
						record.Int("cache.hits", hits),
						record.Int("cache.misses", misses),
					),
				},
				opts...,
			)...,
		)
	}

	for _, tt := range []struct {
		name string

		haveOpts     []FetcherOption
		haveContext  spantest.ContextFunc
		haveKeys     []string
		haveFetchErr error

		want      map[string]string
		assertErr errtest.ErrorAssertion
		wantSpans []record.Span
	}{
		{
			name:        "all hits",
			haveContext: spantest.ParentSpan,
			haveKeys:    []string{"foo"},
			want:        map[string]string{"foo": "foo"},
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				multiFetchSpan(
					spantest.SpanContext(1, 2),
					spantest.SpanContext(1, 1),
					1,
					1,
					0,
				),
				spantest.Root(),
			},
		},
		{
			name:        "hits and misses",
			haveContext: spantest.ParentSpan,
			haveKeys:    []string{"foo", "bar", "baz"},
			want:        map[string]string{"foo": "foo", "bar": "bar", "baz": "baz"},
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				multiFetchSpan(
					spantest.SpanContext(1, 2),
					spantest.SpanContext(1, 1),
					3,
					1,
					2,
				),
				nextSpan(spantest.SpanContext(1, 3), spantest.SpanContext(1, 2)),
				spantest.Root(),
			},
		},
		{
			name:         "fetch fails",
			haveContext:  spantest.ParentSpan,
			haveKeys:     []string{"bar"},
			haveFetchErr: errFetch,
			assertErr:    errtest.ErrorCause(errFetch),
			wantSpans: []record.Span{
				multiFetchSpan(
					spantest.SpanContext(1, 2),
					spantest.SpanContext(1, 1),
					1,
					0,
					1,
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
			haveContext: spantest.NoParentSpan,
			haveKeys:    []string{"foo"},
			want:        map[string]string{"foo": "foo"},
			assertErr:   errtest.NoError(),
		},
		{
			name:        "no parent span with root spans",
			haveOpts:    []FetcherOption{WithTracingRootSpans()},
			haveContext: spantest.NoParentSpan,
			haveKeys:    []string{"bar"},
			want:        map[string]string{"bar": "bar"},
			assertErr:   errtest.NoError(),
			wantSpans: []record.Span{
				multiFetchSpan(
					spantest.SpanContext(1, 1),
					record.SpanContext{},
					1,
					0,
					1,
				),
				nextSpan(spantest.SpanContext(1, 2), spantest.SpanContext(1, 1)),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r         = spantest.NewRecorder()
				ctx, span = tt.haveContext(r.Tracer)
				cache     = NewStringCache[string]()
				fetcher   = WrapMultiFetcher(
					tracedMultiFetcher(r.Tracer, tt.haveFetchErr),
					cache,
					append(tt.haveOpts, WithTracer(r.Tracer))...,
				)
			)

			require.NoError(t, cache.Set("foo", "foo"))

			res, err := fetcher.Fetch(ctx, tt.haveKeys)

			span.End()

			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.want, res)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}
