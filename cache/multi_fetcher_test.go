package cache

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/cache/policy/size"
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

func TestWrapMultiFetcherTracing(t *testing.T) {
	var (
		root     = testSpan("root", spanContext(1, 1), record.SpanContext{})
		fetchErr = errors.New("singleflight: fetch: fetch failed")
		attrs    = func(keys, hits, misses int) []record.Attribute {
			return []record.Attribute{
				record.Int("cache.keys", keys),
				record.Int("cache.hits", hits),
				record.Int("cache.misses", misses),
			}
		}
	)

	for _, tt := range []struct {
		name string

		haveOpts     []FetcherOption
		haveKeys     []string
		haveErr      error
		haveNoParent bool

		wantErr   error
		wantSpans []record.Span
	}{
		{
			name:     "all hits",
			haveKeys: []string{"foo"},
			wantSpans: []record.Span{
				testSpan(
					spanMultiFetch,
					spanContext(1, 2),
					spanContext(1, 1),
					attrs(1, 1, 0)...,
				),
				root,
			},
		},
		{
			name:     "hits and misses",
			haveKeys: []string{"foo", "bar", "baz"},
			wantSpans: []record.Span{
				testSpan(
					spanMultiFetch,
					spanContext(1, 2),
					spanContext(1, 1),
					attrs(3, 1, 2)...,
				),
				testSpan("next", spanContext(1, 3), spanContext(1, 2)),
				root,
			},
		},
		{
			name:     "fetch fails",
			haveKeys: []string{"bar"},
			haveErr:  errFetch,
			wantErr:  errFetch,
			wantSpans: []record.Span{
				withError(
					testSpan(
						spanMultiFetch,
						spanContext(1, 2),
						spanContext(1, 1),
						attrs(1, 0, 1)...,
					),
					fetchErr,
					"*stacktrace.withFrame",
				),
				testSpan("next", spanContext(1, 3), spanContext(1, 2)),
				root,
			},
		},
		{
			name:         "no parent span",
			haveKeys:     []string{"foo"},
			haveNoParent: true,
		},
		{
			name:         "no parent span with root spans",
			haveOpts:     []FetcherOption{WithTracingRootSpans()},
			haveKeys:     []string{"bar"},
			haveNoParent: true,
			wantSpans: []record.Span{
				testSpan(
					spanMultiFetch,
					spanContext(1, 1),
					record.SpanContext{},
					attrs(1, 0, 1)...,
				),
				testSpan("next", spanContext(1, 2), spanContext(1, 1)),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				tracer, c = newTestTracer()
				ctx       = context.Background()
				span      = tracing.NoopSpan
				cache     = NewStringCache[string]()
				fetcher   = WrapMultiFetcher[string, string](
					&staticMultiFetcher[string, string]{
						fn: func(ctx context.Context, ks []string) (map[string]string, error) {
							_, span := tracer.Start(ctx, "next")
							defer span.End()

							res := make(map[string]string, len(ks))

							for _, k := range ks {
								res[k] = k
							}

							return res, tt.haveErr
						},
					},
					cache,
					append(tt.haveOpts, WithTracer(tracer))...,
				)
			)

			require.NoError(t, cache.Set("foo", "foo"))

			if !tt.haveNoParent {
				ctx, span = tracer.Start(ctx, "root")
			}

			_, err := fetcher.Fetch(ctx, tt.haveKeys)

			span.End()

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}
