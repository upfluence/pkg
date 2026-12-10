package cache

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"

	"github.com/upfluence/pkg/v2/cache/policy/size"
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

var (
	t0 = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)

	errFetch = errors.New("fetch failed")
)

func newTestTracer() (tracing.Tracer, *tracingtest.Collector) {
	c := tracingtest.NewCollector()

	return tracing.NewTracer(
		tracing.WithCollector(c),
		tracing.WithIDGenerator(tracingtest.NewIDGenerator()),
		tracing.WithClock(tracingtest.NewClock(t0)),
	), c
}

func spanContext(trace, span uint64) record.SpanContext {
	return record.SpanContext{
		TraceID:    tracingtest.TraceID(trace),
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

func withError(s record.Span, err error, typ string) record.Span {
	s.Events = []record.Event{
		{
			Name: "exception",
			Time: t0,
			Attributes: []record.Attribute{
				record.String("exception.message", err.Error()),
				record.String("exception.type", typ),
			},
		},
	}
	s.Status = record.Status{
		Code:        record.StatusError,
		Description: err.Error(),
	}

	return s
}

func TestWrapFetcherTracing(t *testing.T) {
	var (
		root     = testSpan("root", spanContext(1, 1), record.SpanContext{})
		fetchErr = errors.New("singleflight: fetch: fetch failed")
	)

	for _, tt := range []struct {
		name string

		haveOpts     []FetcherOption
		haveCached   bool
		haveErr      error
		haveNoParent bool

		wantErr   error
		wantSpans []record.Span
	}{
		{
			name:       "hit",
			haveCached: true,
			wantSpans: []record.Span{
				testSpan(
					spanFetch,
					spanContext(1, 2),
					spanContext(1, 1),
					record.Bool("cache.hit", true),
				),
				root,
			},
		},
		{
			name: "miss",
			wantSpans: []record.Span{
				testSpan(
					spanFetch,
					spanContext(1, 2),
					spanContext(1, 1),
					record.Bool("cache.hit", false),
					record.Bool("cache.shared", false),
				),
				testSpan("next", spanContext(1, 3), spanContext(1, 2)),
				root,
			},
		},
		{
			name:    "fetch fails",
			haveErr: errFetch,
			wantErr: errFetch,
			wantSpans: []record.Span{
				withError(
					testSpan(
						spanFetch,
						spanContext(1, 2),
						spanContext(1, 1),
						record.Bool("cache.hit", false),
						record.Bool("cache.shared", false),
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
			haveNoParent: true,
			wantSpans: []record.Span{
				testSpan("next", spanContext(1, 1), record.SpanContext{}),
			},
		},
		{
			name:         "no parent span with root spans",
			haveOpts:     []FetcherOption{WithTracingRootSpans()},
			haveNoParent: true,
			wantSpans: []record.Span{
				testSpan(
					spanFetch,
					spanContext(1, 1),
					record.SpanContext{},
					record.Bool("cache.hit", false),
					record.Bool("cache.shared", false),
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
				fetcher   = WrapFetcher[string, string](
					&staticFetcher[string, string]{
						fn: func(ctx context.Context, _ string) (string, error) {
							_, span := tracer.Start(ctx, "next")
							defer span.End()

							return "bar", tt.haveErr
						},
					},
					cache,
					append(tt.haveOpts, WithTracer(tracer))...,
				)
			)

			if tt.haveCached {
				require.NoError(t, cache.Set("foo", "bar"))
			}

			if !tt.haveNoParent {
				ctx, span = tracer.Start(ctx, "root")
			}

			_, err := fetcher.Fetch(ctx, "foo")

			span.End()

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}

func TestWrapFetcherTracingShared(t *testing.T) {
	var (
		tracer, c = newTestTracer()
		wg        sync.WaitGroup

		startedc = make(chan struct{})
		releasec = make(chan struct{})

		fetcher = WrapFetcher[string, string](
			&staticFetcher[string, string]{
				fn: func(ctx context.Context, _ string) (string, error) {
					_, span := tracer.Start(ctx, "next")
					defer span.End()

					close(startedc)
					<-releasec

					return "bar", nil
				},
			},
			NewStringCache[string](),
			WithTracer(tracer),
		)

		vs   [2]string
		errs [2]error

		fetch = func(i int, name string) {
			defer wg.Done()

			ctx, span := tracer.Start(context.Background(), name)
			defer span.End()

			vs[i], errs[i] = fetcher.Fetch(ctx, "foo")
		}
	)

	wg.Add(2)

	go fetch(0, "leader")

	<-startedc

	go fetch(1, "follower")

	time.Sleep(10 * time.Millisecond)
	close(releasec)
	wg.Wait()

	require.Equal(t, [2]error{}, errs)
	assert.Equal(t, [2]string{"bar", "bar"}, vs)

	follower := testSpan(
		spanFetch,
		spanContext(2, 5),
		spanContext(2, 4),
		record.Bool("cache.hit", false),
		record.Bool("cache.shared", true),
	)

	follower.Events = []record.Event{
		{
			Name: "singleflight.join",
			Time: t0,
			Attributes: []record.Attribute{
				record.String(
					"singleflight.leader.trace_id",
					tracingtest.TraceID(1).String(),
				),
				record.String(
					"singleflight.leader.span_id",
					tracingtest.SpanID(2).String(),
				),
			},
		},
	}

	assert.Equal(
		t,
		[]record.Span{
			testSpan(
				spanFetch,
				spanContext(1, 2),
				spanContext(1, 1),
				record.Bool("cache.hit", false),
				record.Bool("cache.shared", false),
			),
			follower,
			testSpan("follower", spanContext(2, 4), record.SpanContext{}),
			testSpan("leader", spanContext(1, 1), record.SpanContext{}),
			testSpan("next", spanContext(1, 3), spanContext(1, 2)),
		},
		c.Spans(),
	)
}
