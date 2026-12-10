package executor

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/lock"
	"github.com/upfluence/pkg/v2/log"
)

const (
	spanExecute = "lock.execute"

	attrName     = "lock.name"
	attrAcquired = "lock.acquired"

	eventLost = "lock.lost"
)

type TaskWrapper struct {
	l lock.Lock

	executorOptions
}

func NewTaskWrapper(l lock.Lock, opts ...ExecutorOption) *TaskWrapper {
	var tw = TaskWrapper{l: l, executorOptions: defaultExecutorOptions}

	for _, opt := range opts {
		opt(&tw.executorOptions)
	}

	return &tw
}

func (tw *TaskWrapper) Execute(ctx context.Context, t Task) error {
	var attrs []record.Attribute

	if s, ok := tw.l.(fmt.Stringer); ok {
		attrs = append(attrs, record.Stringer(attrName, s))
	}

	ctx, span := tw.tracer.Start(
		ctx,
		spanExecute,
		tracing.WithAttributes(attrs...),
	)

	acquired, err := tw.execute(ctx, span, t)

	span.SetAttributes(record.Bool(attrAcquired, acquired))

	skipped := !acquired && tw.noWait && errors.Is(err, lock.ErrAlreadyAcquired)

	if err != nil && !skipped {
		span.RecordError(err)
		span.SetStatus(record.StatusError, err.Error())
	}

	span.End()

	return err
}

func (tw *TaskWrapper) execute(ctx context.Context, span tracing.Span, t Task) (bool, error) {
	var (
		wg sync.WaitGroup

		log     = log.WithContext(ctx).WithField(log.Field("lock", tw.l))
		le, err = tw.l.Acquire(ctx, tw.acquireOptions())
		lost    = sync.OnceFunc(func() { span.AddEvent(eventLost) })
	)

	if err != nil {
		return false, err //nolint:wrapcheck
	}

	cctx, cancel := context.WithCancel(ctx)

	wg.Add(2)

	go func() {
		select {
		case <-le.Done():
			lost()
			cancel()
		case <-cctx.Done():
		}

		wg.Done()
	}()

	go func() {
		t := tw.clock.Timer(tw.renewInterval)

		for {
			select {
			case <-cctx.Done():
				t.Stop()
				wg.Done()

				return
			case <-t.C():
				kerr := le.KeepAlive(ctx, tw.deadline())

				switch {
				case kerr == nil || isContextError(kerr):
				case errors.Is(kerr, lock.ErrLeaseNotFound):
					if cctx.Err() == nil {
						lost()
						log.WithError(kerr).Error("lost lease")
					}

					cancel()
				default:
					log.WithError(kerr).Error("cant renew lock")
				}
			}

			t.Reset(tw.renewInterval)
		}
	}()

	err = t(cctx)

	cancel()
	wg.Wait()

	if rerr := le.Release(
		ctx,
	); rerr != nil && !errors.Is(rerr, lock.ErrLeaseNotFound) && !isContextError(rerr) {
		log.WithError(rerr).Error("cant release lock")
	}

	return true, err
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
