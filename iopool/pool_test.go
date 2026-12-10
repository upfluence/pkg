package iopool

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"
)

type entity struct {
	opened  int32
	openErr error
	isOpen  bool

	closed   int32
	closeErr error
}

func (e *entity) Close() error {
	atomic.AddInt32(&e.closed, 1)
	return e.closeErr
}

func (e *entity) Open(context.Context) error {
	atomic.AddInt32(&e.opened, 1)
	return e.openErr
}

func (e *entity) IsOpen() bool {
	return e.isOpen
}

func TestGarbageIdleConnections(t *testing.T) {
	e := &entity{isOpen: true}
	p := NewPool[*entity](
		func(context.Context) (*entity, error) { return e, nil },
		WithIdleTimeout(100*time.Millisecond),
	)

	v, err := p.Get(context.Background())
	assert.Nil(t, err)
	assert.Equal(t, v, e)

	assert.Nil(t, p.Put(v))

	time.Sleep(150 * time.Millisecond)
	assert.Equal(t, int32(1), atomic.LoadInt32(&e.closed))

	assert.Equal(t, 9, len(p.createc))
	assert.Equal(t, 1, len(p.poolc))

	v, err = p.Get(context.Background())
	assert.Nil(t, err)

	assert.Equal(t, 9, len(p.createc))
	assert.Equal(t, 0, len(p.poolc))

	assert.Nil(t, p.Discard(v))

	assert.Equal(t, 10, len(p.createc))
	assert.Equal(t, 0, len(p.poolc))

	assert.Nil(t, p.Close())
}

func TestReuseConnections(t *testing.T) {
	e := &entity{isOpen: true}
	p := NewPool[*entity](
		func(context.Context) (*entity, error) { return e, nil },
		WithIdleTimeout(100*time.Millisecond),
	)

	v1, err := p.Get(context.Background())
	assert.Nil(t, err)

	assert.Nil(t, p.Put(v1))

	v2, err := p.Get(context.Background())
	assert.Nil(t, err)
	assert.Equal(t, v1, v2)

	assert.Nil(t, p.Put(v2))

	assert.Nil(t, p.Close())
}

func TestCloseSync(t *testing.T) {
	e := &entity{isOpen: true}
	p := NewPool[*entity](
		func(context.Context) (*entity, error) { return e, nil },
		WithIdleTimeout(100*time.Millisecond),
	)

	assert.True(t, p.IsOpen())

	p.Get(context.Background())

	go func() {
		time.Sleep(time.Millisecond)
		assert.Nil(t, p.Put(e))
	}()

	assert.Nil(t, p.Close())

	assert.False(t, p.IsOpen())
	assert.Equal(t, int32(1), atomic.LoadInt32(&e.closed))

	eg, err := p.Get(context.Background())
	assert.Nil(t, eg)
	assert.Equal(t, ErrClosed, err)
}

func TestLimitedIdleSize(t *testing.T) {
	i := 0
	es := []*entity{
		{isOpen: true},
		{isOpen: true},
		{isOpen: true},
	}

	p := NewPool[*entity](
		func(context.Context) (*entity, error) {
			i++
			return es[i-1], nil
		},
		WithMaxIdle(1),
	)

	e1, err := p.Get(context.Background())
	assert.Nil(t, err)
	assert.Equal(t, es[0], e1)

	e2, err := p.Get(context.Background())
	assert.Nil(t, err)
	assert.Equal(t, es[1], e2)

	assert.Nil(t, p.Put(e1))
	assert.Nil(t, p.Put(e2))

	assert.Equal(t, int32(0), atomic.LoadInt32(&es[0].closed))
	assert.Equal(t, int32(1), atomic.LoadInt32(&es[1].closed))

	p.Close()
}

func TestConcurrentPut(t *testing.T) {
	i := 0
	es := []*entity{
		{isOpen: true},
	}

	p := NewPool[*entity](
		func(context.Context) (*entity, error) {
			i++
			return es[i-1], nil
		},
		WithSize(1),
	)

	wg := sync.WaitGroup{}
	wg.Add(2)
	e1, err := p.Get(context.Background())
	assert.Nil(t, err)
	assert.Equal(t, es[0], e1)

	go func() {
		e2, err := p.Get(context.Background())
		assert.Nil(t, err)
		assert.Equal(t, es[0], e2)
		wg.Done()
	}()

	go func() {
		time.Sleep(10 * time.Millisecond)
		assert.Nil(t, p.Put(e1))
		wg.Done()
	}()

	wg.Wait()

	p.Put(es[0])
	p.Close()
}

func TestConcurrentDiscard(t *testing.T) {
	i := 0
	es := []*entity{
		{isOpen: true},
		{isOpen: true},
	}

	p := NewPool[*entity](
		func(context.Context) (*entity, error) {
			i++
			return es[i-1], nil
		},
		WithSize(1),
	)

	wg := sync.WaitGroup{}
	wg.Add(2)
	e1, err := p.Get(context.Background())
	assert.Nil(t, err)
	assert.Equal(t, es[0], e1)

	go func() {
		e2, err := p.Get(context.Background())
		assert.Nil(t, err)
		assert.Equal(t, es[1], e2)
		wg.Done()
	}()

	go func() {
		assert.Nil(t, p.Discard(e1))
		wg.Done()
	}()

	wg.Wait()
	p.Discard(es[1])
	p.Close()
}

func TestConcurrentGetPutDiscard(t *testing.T) {
	p := NewPool[*entity](
		func(context.Context) (*entity, error) {
			return &entity{isOpen: true}, nil
		},
		WithSize(4),
	)

	var wg sync.WaitGroup

	for i := range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for j := range 100 {
				e, err := p.Get(context.Background())

				if !assert.NoError(t, err) {
					return
				}

				if (i+j)%3 == 0 {
					assert.NoError(t, p.Discard(e))
				} else {
					assert.NoError(t, p.Put(e))
				}
			}
		}()
	}

	wg.Wait()

	assert.Equal(t, int64(0), p.Stats().InUse)
	assert.NoError(t, p.Close())
}

func TestGetTracing(t *testing.T) {
	var (
		t0 = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)

		errFactory = errors.New("factory failed")
		errOpen    = errors.New("open failed")

		sc = func(span uint64) record.SpanContext {
			return record.SpanContext{
				TraceID:    tracingtest.TraceID(1),
				SpanID:     tracingtest.SpanID(span),
				TraceFlags: record.FlagsSampled,
			}
		}
		errorEvent = func(err error, typ string) record.Event {
			return record.Event{
				Name: "exception",
				Time: t0,
				Attributes: []record.Attribute{
					record.String("exception.message", err.Error()),
					record.String("exception.type", typ),
				},
			}
		}
		errorStatus = func(err error) record.Status {
			return record.Status{
				Code:        record.StatusError,
				Description: err.Error(),
			}
		}
		getAttributes = func(size, idle, checkedOut, stale int, source string) []record.Attribute {
			attrs := []record.Attribute{
				record.Int("pool.size", size),
				record.Int("pool.idle", idle),
				record.Int("pool.checked_out", checkedOut),
				record.Int("pool.get.stale", stale),
			}

			if source != "" {
				attrs = append(attrs, record.String("pool.get.source", source))
			}

			return attrs
		}

		root = record.Span{
			Name:        "root",
			SpanContext: sc(1),
			StartTime:   t0,
			EndTime:     t0,
		}
		openSpan = record.Span{
			Name:        spanOpen,
			SpanContext: sc(3),
			Parent:      sc(2),
			StartTime:   t0,
			EndTime:     t0,
		}
	)

	for _, tt := range []struct {
		name string

		haveOpts       []Option
		haveFactoryErr error
		haveOpenErr    error
		haveNoParent   bool
		haveCanceled   bool
		haveSetup      func(*testing.T, *Pool[*entity]) []*entity

		wantErr   error
		wantSpans []record.Span
	}{
		{
			name: "new entity",
			wantSpans: []record.Span{
				{
					Name:        spanGet,
					SpanContext: sc(2),
					Parent:      sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  getAttributes(10, 0, 0, 0, "new"),
				},
				openSpan,
				root,
			},
		},
		{
			name: "idle entity",
			haveSetup: func(t *testing.T, p *Pool[*entity]) []*entity {
				e, err := p.Get(context.Background())

				require.NoError(t, err)
				require.NoError(t, p.Put(e))

				return nil
			},
			wantSpans: []record.Span{
				{
					Name:        spanGet,
					SpanContext: sc(2),
					Parent:      sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  getAttributes(10, 1, 0, 0, "idle"),
				},
				root,
			},
		},
		{
			name: "stale idle entity replaced by a new one",
			haveSetup: func(t *testing.T, p *Pool[*entity]) []*entity {
				e, err := p.Get(context.Background())

				require.NoError(t, err)
				require.NoError(t, p.Put(e))

				e.isOpen = false

				return nil
			},
			wantSpans: []record.Span{
				{
					Name:        spanGet,
					SpanContext: sc(2),
					Parent:      sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  getAttributes(10, 1, 0, 1, "new"),
				},
				openSpan,
				root,
			},
		},
		{
			name:         "context canceled while the pool is full",
			haveOpts:     []Option{WithSize(1)},
			haveCanceled: true,
			haveSetup: func(t *testing.T, p *Pool[*entity]) []*entity {
				e, err := p.Get(context.Background())

				require.NoError(t, err)

				return []*entity{e}
			},
			wantErr: context.Canceled,
			wantSpans: []record.Span{
				{
					Name:        spanGet,
					SpanContext: sc(2),
					Parent:      sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  getAttributes(1, 0, 1, 0, ""),
					Events: []record.Event{
						errorEvent(context.Canceled, "*errors.errorString"),
					},
					Status: errorStatus(context.Canceled),
				},
				root,
			},
		},
		{
			name:           "factory fails",
			haveFactoryErr: errFactory,
			wantErr:        errFactory,
			wantSpans: []record.Span{
				{
					Name:        spanGet,
					SpanContext: sc(2),
					Parent:      sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  getAttributes(10, 0, 0, 0, ""),
					Events: []record.Event{
						errorEvent(errFactory, "*opaque.opaqueError"),
					},
					Status: errorStatus(errFactory),
				},
				{
					Name:        spanOpen,
					SpanContext: sc(3),
					Parent:      sc(2),
					StartTime:   t0,
					EndTime:     t0,
					Events: []record.Event{
						errorEvent(errFactory, "*opaque.opaqueError"),
					},
					Status: errorStatus(errFactory),
				},
				root,
			},
		},
		{
			name:        "open fails",
			haveOpenErr: errOpen,
			wantErr:     errOpen,
			wantSpans: []record.Span{
				{
					Name:        spanGet,
					SpanContext: sc(2),
					Parent:      sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  getAttributes(10, 0, 0, 0, ""),
					Events: []record.Event{
						errorEvent(errOpen, "*opaque.opaqueError"),
					},
					Status: errorStatus(errOpen),
				},
				{
					Name:        spanOpen,
					SpanContext: sc(3),
					Parent:      sc(2),
					StartTime:   t0,
					EndTime:     t0,
					Events: []record.Event{
						errorEvent(errOpen, "*opaque.opaqueError"),
					},
					Status: errorStatus(errOpen),
				},
				root,
			},
		},
		{
			name:         "no parent span",
			haveNoParent: true,
		},
		{
			name:         "no parent span with root spans",
			haveOpts:     []Option{WithTracingRootSpans()},
			haveNoParent: true,
			wantSpans: []record.Span{
				{
					Name:        spanGet,
					SpanContext: sc(1),
					StartTime:   t0,
					EndTime:     t0,
					Attributes:  getAttributes(10, 0, 0, 0, "new"),
				},
				{
					Name:        spanOpen,
					SpanContext: sc(2),
					Parent:      sc(1),
					StartTime:   t0,
					EndTime:     t0,
				},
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

				ctx  = context.Background()
				span = tracing.NoopSpan
				held []*entity

				p = NewPool(
					func(context.Context) (*entity, error) {
						if tt.haveFactoryErr != nil {
							return nil, tt.haveFactoryErr
						}

						return &entity{isOpen: true, openErr: tt.haveOpenErr}, nil
					},
					append(tt.haveOpts, WithTracer(tracer))...,
				)
			)

			if tt.haveSetup != nil {
				held = tt.haveSetup(t, p)
			}

			if !tt.haveNoParent {
				ctx, span = tracer.Start(ctx, "root")
			}

			if tt.haveCanceled {
				var cancel context.CancelFunc

				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}

			e, err := p.Get(ctx)

			span.End()

			if err == nil {
				held = append(held, e)
			}

			for _, e := range held {
				require.NoError(t, p.Discard(e))
			}

			require.NoError(t, p.Close())

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}
