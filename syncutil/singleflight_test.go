package syncutil

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"
)

func TestSingleflightDedup(t *testing.T) {
	var (
		sf  Singleflight[int32]
		ctr int32
		wg  sync.WaitGroup

		ctx   = context.Background()
		donec = make(chan struct{})
	)

	fn := func(context.Context) (int32, error) {
		res := atomic.AddInt32(&ctr, 1)
		<-donec
		return res, nil
	}

	wg.Add(2)

	go func() {
		ok, res, err := sf.Do(ctx, fn)

		assert.Equal(t, res, int32(1))
		assert.True(t, ok)
		assert.Nil(t, err)

		wg.Done()
	}()

	time.Sleep(10 * time.Millisecond)

	go func() {
		ok, res, err := sf.Do(ctx, fn)

		assert.Equal(t, res, int32(1))
		assert.False(t, ok)
		assert.Nil(t, err)

		wg.Done()
	}()

	time.Sleep(10 * time.Millisecond)
	close(donec)

	wg.Wait()

	assert.Equal(t, int32(1), atomic.LoadInt32(&ctr))

	err := sf.Close()
	assert.Nil(t, err)
}

func TestSingleflightDedupEarlyCancel(t *testing.T) {
	var (
		sf  Singleflight[int32]
		ctr int32
		wg  sync.WaitGroup

		ctx   = context.Background()
		donec = make(chan struct{})
	)

	fn := func(context.Context) (int32, error) {
		res := atomic.AddInt32(&ctr, 1)
		<-donec
		return res, nil
	}

	wg.Add(2)

	go func() {
		cctx, cancel := context.WithCancel(ctx)
		cancel()

		ok, _, err := sf.Do(cctx, fn)

		assert.True(t, ok)
		assert.Equal(t, context.Canceled, err)

		wg.Done()
	}()

	time.Sleep(10 * time.Millisecond)

	go func() {
		ok, res, err := sf.Do(ctx, fn)

		assert.Equal(t, res, int32(1))
		assert.False(t, ok)
		assert.Nil(t, err)

		wg.Done()
	}()

	time.Sleep(10 * time.Millisecond)
	close(donec)

	wg.Wait()

	assert.Equal(t, int32(1), atomic.LoadInt32(&ctr))

	sf.Close()
}

func TestSingleflightStopOnClose(t *testing.T) {
	var (
		sf  Singleflight[int32]
		ctr int32
		wg  sync.WaitGroup

		ctx   = context.Background()
		donec = make(chan struct{})
	)

	fn := func(ctx context.Context) (int32, error) {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-donec:
		}

		res := atomic.AddInt32(&ctr, 1)
		return res, nil
	}

	wg.Add(1)

	go func() {
		ok, _, err := sf.Do(ctx, fn)

		assert.True(t, ok)
		assert.Equal(t, context.Canceled, err)

		wg.Done()
	}()

	time.Sleep(10 * time.Millisecond)

	sf.Close()
	close(donec)

	wg.Wait()

	assert.Equal(t, int32(0), atomic.LoadInt32(&ctr))
}

type ctxKey struct{}

func TestSingleflightContextValues(t *testing.T) {
	var sf Singleflight[any]

	ok, v, err := sf.Do(
		context.WithValue(context.Background(), ctxKey{}, "foo"),
		func(ctx context.Context) (any, error) {
			return ctx.Value(ctxKey{}), nil
		},
	)

	assert.True(t, ok)
	assert.Equal(t, "foo", v)
	assert.NoError(t, err)
	assert.NoError(t, sf.Close())
}

func TestSingleflightIgnoreCallerCancel(t *testing.T) {
	var (
		sf Singleflight[int32]

		ctx, cancel = context.WithCancel(context.Background())
		startedc    = make(chan struct{})
		returnedc   = make(chan struct{})
		resc        = make(chan error, 1)
	)

	go func() {
		<-startedc
		cancel()
	}()

	_, _, err := sf.Do(
		ctx,
		func(ctx context.Context) (int32, error) {
			close(startedc)
			<-returnedc

			resc <- ctx.Err()

			return 0, nil
		},
	)

	assert.Equal(t, context.Canceled, err)

	close(returnedc)

	assert.NoError(t, <-resc)
	assert.NoError(t, sf.Close())
}

func TestSingleflightJoinTracing(t *testing.T) {
	var (
		t0 = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)

		testSpan = func(name string, trace, span uint64, events ...record.Event) record.Span {
			return record.Span{
				Name: name,
				SpanContext: record.SpanContext{
					TraceID:    tracingtest.TraceID(trace),
					SpanID:     tracingtest.SpanID(span),
					TraceFlags: record.FlagsSampled,
				},
				StartTime: t0,
				EndTime:   t0,
				Events:    events,
			}
		}
	)

	for _, tt := range []struct {
		name string

		haveLeaderSpan bool

		wantSpans []record.Span
	}{
		{
			name:           "leader with a span",
			haveLeaderSpan: true,
			wantSpans: []record.Span{
				testSpan(
					"follower",
					2,
					2,
					record.Event{
						Name: "singleflight.join",
						Time: t0,
						Attributes: []record.Attribute{
							record.String(
								"singleflight.leader.trace_id",
								"00000000000000000000000000000001",
							),
							record.String(
								"singleflight.leader.span_id",
								"0000000000000001",
							),
						},
					},
				),
				testSpan("leader", 1, 1),
			},
		},
		{
			name: "leader without a span",
			wantSpans: []record.Span{
				testSpan(
					"follower",
					1,
					1,
					record.Event{Name: "singleflight.join", Time: t0},
				),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				c      = tracingtest.NewCollector()
				tracer = tracing.NewTracer(
					tracing.WithCollector(c),
					tracing.WithIDGenerator(tracingtest.NewIDGenerator()),
					tracing.WithClock(tracingtest.NewClock(t0)),
				)

				sf Singleflight[int]
				wg sync.WaitGroup

				startedc = make(chan struct{})
				releasec = make(chan struct{})

				leaderCtx  = context.Background()
				leaderSpan = tracing.NoopSpan

				oks [2]bool
			)

			if tt.haveLeaderSpan {
				leaderCtx, leaderSpan = tracer.Start(leaderCtx, "leader")
			}

			wg.Add(2)

			go func() {
				defer wg.Done()

				oks[0], _, _ = sf.Do(
					leaderCtx,
					func(context.Context) (int, error) {
						close(startedc)
						<-releasec

						return 1, nil
					},
				)
			}()

			<-startedc

			followerCtx, followerSpan := tracer.Start(
				context.Background(),
				"follower",
			)

			go func() {
				defer wg.Done()

				oks[1], _, _ = sf.Do(
					followerCtx,
					func(context.Context) (int, error) { return 2, nil },
				)
			}()

			for {
				sf.mu.Lock()
				n := len(sf.chs)
				sf.mu.Unlock()

				if n == 2 {
					break
				}

				runtime.Gosched()
			}

			close(releasec)
			wg.Wait()

			followerSpan.End()
			leaderSpan.End()

			assert.Equal(t, [2]bool{true, false}, oks)
			assert.Equal(t, tt.wantSpans, c.Spans())
			assert.NoError(t, sf.Close())
		})
	}
}
