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
	"github.com/upfluence/errors/errtest"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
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

func openEntity(context.Context) (*entity, error) {
	return &entity{isOpen: true}, nil
}

func failingOpen(err error) Factory[*entity] {
	return func(context.Context) (*entity, error) {
		return &entity{isOpen: true, openErr: err}, nil
	}
}

func failingFactory(err error) Factory[*entity] {
	return func(context.Context) (*entity, error) { return nil, err }
}

func noSetup(*testing.T, *Pool[*entity]) {}

func idleEntity(t *testing.T, p *Pool[*entity]) {
	e, err := p.Get(context.Background())

	require.NoError(t, err)
	require.NoError(t, p.Put(e))
}

func staleEntity(t *testing.T, p *Pool[*entity]) {
	e, err := p.Get(context.Background())

	require.NoError(t, err)
	require.NoError(t, p.Put(e))

	e.isOpen = false
}

func checkedOutEntity(t *testing.T, p *Pool[*entity]) {
	e, err := p.Get(context.Background())

	require.NoError(t, err)

	t.Cleanup(func() { assert.NoError(t, p.Discard(e)) })
}

func gotEntity(t *testing.T, p *Pool[*entity], e *entity) {
	assert.Equal(t, &entity{opened: 1, isOpen: true}, e)
	assert.NoError(t, p.Discard(e))
}

func noEntity(t *testing.T, _ *Pool[*entity], e *entity) {
	assert.Nil(t, e)
}

func TestGetTracing(t *testing.T) {
	var (
		errFactory = errors.New("factory failed")
		errOpen    = errors.New("open failed")

		getAttributes = func(size, idle, checkedOut, stale int) spantest.SpanOption {
			return spantest.WithAttributes(
				record.Int("pool.size", size),
				record.Int("pool.idle", idle),
				record.Int("pool.checked_out", checkedOut),
				record.Int("pool.get.stale", stale),
			)
		}
		sourceAttribute = func(source string) spantest.SpanOption {
			return spantest.WithAttributes(record.String("pool.get.source", source))
		}
		getSpan = func(opts ...spantest.SpanOption) record.Span {
			return spantest.Span(
				spanGet,
				spantest.SpanContext(1, 2),
				append(
					[]spantest.SpanOption{
						spantest.WithParent(spantest.SpanContext(1, 1)),
					},
					opts...,
				)...,
			)
		}
		openSpan = func(opts ...spantest.SpanOption) record.Span {
			return spantest.Span(
				spanOpen,
				spantest.SpanContext(1, 3),
				append(
					[]spantest.SpanOption{
						spantest.WithParent(spantest.SpanContext(1, 2)),
					},
					opts...,
				)...,
			)
		}
	)

	for _, tt := range []struct {
		name string

		haveOpts    []Option
		haveFactory Factory[*entity]
		haveSetup   func(*testing.T, *Pool[*entity])
		haveContext spantest.ContextFunc

		assertEntity func(*testing.T, *Pool[*entity], *entity)
		assertErr    errtest.ErrorAssertion
		wantSpans    []record.Span
	}{
		{
			name:         "new entity",
			haveFactory:  openEntity,
			haveSetup:    noSetup,
			haveContext:  spantest.ParentSpan,
			assertEntity: gotEntity,
			assertErr:    errtest.NoError(),
			wantSpans: []record.Span{
				getSpan(getAttributes(10, 0, 0, 0), sourceAttribute("new")),
				openSpan(),
				spantest.Root(),
			},
		},
		{
			name:         "idle entity",
			haveFactory:  openEntity,
			haveSetup:    idleEntity,
			haveContext:  spantest.ParentSpan,
			assertEntity: gotEntity,
			assertErr:    errtest.NoError(),
			wantSpans: []record.Span{
				getSpan(getAttributes(10, 1, 0, 0), sourceAttribute("idle")),
				spantest.Root(),
			},
		},
		{
			name:         "stale idle entity replaced by a new one",
			haveFactory:  openEntity,
			haveSetup:    staleEntity,
			haveContext:  spantest.ParentSpan,
			assertEntity: gotEntity,
			assertErr:    errtest.NoError(),
			wantSpans: []record.Span{
				getSpan(getAttributes(10, 1, 0, 1), sourceAttribute("new")),
				openSpan(),
				spantest.Root(),
			},
		},
		{
			name:         "context canceled while the pool is full",
			haveOpts:     []Option{WithSize(1)},
			haveFactory:  openEntity,
			haveSetup:    checkedOutEntity,
			haveContext:  spantest.Canceled(spantest.ParentSpan),
			assertEntity: noEntity,
			assertErr:    errtest.ErrorEqual(context.Canceled),
			wantSpans: []record.Span{
				getSpan(
					getAttributes(1, 0, 1, 0),
					spantest.WithError(context.Canceled),
				),
				spantest.Root(),
			},
		},
		{
			name:         "factory fails",
			haveFactory:  failingFactory(errFactory),
			haveSetup:    noSetup,
			haveContext:  spantest.ParentSpan,
			assertEntity: noEntity,
			assertErr:    errtest.ErrorEqual(errFactory),
			wantSpans: []record.Span{
				getSpan(
					getAttributes(10, 0, 0, 0),
					spantest.WithError(errFactory),
				),
				openSpan(spantest.WithError(errFactory)),
				spantest.Root(),
			},
		},
		{
			name:         "open fails",
			haveFactory:  failingOpen(errOpen),
			haveSetup:    noSetup,
			haveContext:  spantest.ParentSpan,
			assertEntity: noEntity,
			assertErr:    errtest.ErrorEqual(errOpen),
			wantSpans: []record.Span{
				getSpan(getAttributes(10, 0, 0, 0), spantest.WithError(errOpen)),
				openSpan(spantest.WithError(errOpen)),
				spantest.Root(),
			},
		},
		{
			name:         "no parent span",
			haveFactory:  openEntity,
			haveSetup:    noSetup,
			haveContext:  spantest.NoParentSpan,
			assertEntity: gotEntity,
			assertErr:    errtest.NoError(),
		},
		{
			name:         "no parent span with root spans",
			haveOpts:     []Option{WithTracingRootSpans()},
			haveFactory:  openEntity,
			haveSetup:    noSetup,
			haveContext:  spantest.NoParentSpan,
			assertEntity: gotEntity,
			assertErr:    errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					spanGet,
					spantest.SpanContext(1, 1),
					getAttributes(10, 0, 0, 0),
					sourceAttribute("new"),
				),
				spantest.Span(
					spanOpen,
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
				),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r = spantest.NewRecorder()
				p = NewPool(
					tt.haveFactory,
					append(tt.haveOpts, WithTracer(r.Tracer))...,
				)
			)

			t.Cleanup(func() { assert.NoError(t, p.Close()) })

			tt.haveSetup(t, p)

			ctx, span := tt.haveContext(r.Tracer)

			e, err := p.Get(ctx)

			span.End()

			tt.assertEntity(t, p, e)
			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}
