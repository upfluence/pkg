package backoff

import (
	"context"
	"sync/atomic"

	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/timeutil"
)

var ErrCanceled = errors.New("backoff: strategy canceled")

const (
	eventWait     = "backoff.wait"
	eventCanceled = "backoff.canceled"

	attrAttempt = "backoff.attempt"
	attrDelay   = "backoff.delay_ms"
)

type WaiterOption func(*Waiter)

func WithClock(c timeutil.Clock) WaiterOption {
	return func(w *Waiter) { w.c = c }
}

type Waiter struct {
	s Strategy
	c timeutil.Clock

	i int32
}

func NewWaiter(s Strategy, opts ...WaiterOption) *Waiter {
	var w = Waiter{s: s, c: timeutil.Background()}

	for _, opt := range opts {
		opt(&w)
	}

	return &w
}

func (w *Waiter) Reset() { atomic.StoreInt32(&w.i, 0) }

// Wait waits for the delay the strategy gives for the next attempt. When the
// context carries a recording span, a backoff.wait event, with the attempt
// and the delay, is added to it, or a backoff.canceled event when the
// strategy gives up.
func (w *Waiter) Wait(ctx context.Context) error {
	i := atomic.AddInt32(&w.i, 1)

	d, err := w.s.Backoff(int(i))

	if err != nil {
		return err
	}

	span := tracing.SpanFromContext(ctx)

	if d == Canceled {
		if span.IsRecording() {
			span.AddEvent(eventCanceled, record.Int(attrAttempt, int(i)))
		}

		return ErrCanceled
	}

	if span.IsRecording() {
		span.AddEvent(
			eventWait,
			record.Int(attrAttempt, int(i)),
			record.Int64(attrDelay, d.Milliseconds()),
		)
	}

	t := w.c.Timer(d)

	defer t.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C():
		return nil
	}
}
