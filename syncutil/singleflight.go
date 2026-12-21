package syncutil

import (
	"context"
	"sync"

	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
)

const (
	eventJoin = "singleflight.join"

	attrLeaderTraceID = "singleflight.leader.trace_id"
	attrLeaderSpanID  = "singleflight.leader.span_id"
)

type result[T any] struct {
	res T
	err error
}

type Singleflight[T any] struct {
	ctx    context.Context
	cancel context.CancelFunc
	once   sync.Once
	wg     sync.WaitGroup

	mu     sync.Mutex
	chs    []chan<- result[T]
	leader record.SpanContext
}

func (sf *Singleflight[T]) init() {
	sf.once.Do(func() {
		sf.ctx, sf.cancel = context.WithCancel(context.Background())
	})
}

// Do calls fn, unless a call is already in flight, and waits for its result.
// It reports whether this call executed fn.
//
// fn receives the values of the context of the call that executed it, e.g.
// its span or its logger fields, but not its deadline nor its cancellation
// as the result is shared with the other callers. It is canceled by Close.
//
// When a call joins the one in flight and its context carries a recording
// span, a singleflight.join event is added to the span, with the trace and
// span IDs of the span of the call executing fn, if any.
func (sf *Singleflight[T]) Do(ctx context.Context, fn func(context.Context) (T, error)) (bool, T, error) {
	sf.init()

	var (
		ch     = make(chan result[T], 1)
		leader record.SpanContext
	)

	sf.mu.Lock()
	sf.chs = append(sf.chs, ch)
	executor := len(sf.chs) == 1

	if executor {
		sf.leader = tracing.SpanContextFromContext(ctx)
		sf.wg.Add(1)

		go func() {
			fctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			stop := context.AfterFunc(sf.ctx, cancel)

			val, err := fn(fctx)

			stop()
			cancel()

			res := result[T]{res: val, err: err}

			sf.mu.Lock()

			for _, ch := range sf.chs {
				ch <- res
				close(ch)
			}

			sf.chs = nil
			sf.leader = record.SpanContext{}

			sf.mu.Unlock()

			sf.wg.Done()
		}()
	} else {
		leader = sf.leader
	}

	sf.mu.Unlock()

	if !executor {
		recordJoin(ctx, leader)
	}

	select {
	case <-ctx.Done():
		var zero T
		return executor, zero, ctx.Err()
	case res := <-ch:
		return executor, res.res, res.err
	}
}

func recordJoin(ctx context.Context, leader record.SpanContext) {
	span := tracing.SpanFromContext(ctx)

	if !span.IsRecording() {
		return
	}

	if !leader.IsValid() {
		span.AddEvent(eventJoin)

		return
	}

	span.AddEvent(
		eventJoin,
		record.String(attrLeaderTraceID, leader.TraceID.String()),
		record.String(attrLeaderSpanID, leader.SpanID.String()),
	)
}

func (sf *Singleflight[T]) Close() error {
	sf.init()
	sf.cancel()
	sf.wg.Wait()
	return nil
}
