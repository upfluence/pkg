package executor

import (
	"context"
	"time"

	"github.com/upfluence/tracing"

	"github.com/upfluence/pkg/v2/internal/tracingutil"
	"github.com/upfluence/pkg/v2/lock"
	"github.com/upfluence/pkg/v2/timeutil"
)

var defaultExecutorOptions = executorOptions{
	lockDuration:  30 * time.Second,
	renewInterval: 10 * time.Second,
	clock:         timeutil.Background(),

	// An execution is a unit of work, traced even without a parent span.
	tracing: tracingutil.Options{RootSpans: true},
}

type executorOptions struct {
	clock timeutil.Clock

	lockDuration  time.Duration
	renewInterval time.Duration

	noWait bool
	op     lock.OpType

	tracing tracingutil.Options
}

func (eos executorOptions) deadline() time.Time {
	return eos.clock.Now().Add(eos.lockDuration)
}

func (eos executorOptions) acquireOptions() lock.AcquireOptions {
	return lock.AcquireOptions{
		NoWait:   eos.noWait,
		Deadline: eos.deadline(),
		Op:       eos.op,
	}
}

type Task func(context.Context) error
type ExecutorOption func(*executorOptions)

func WithLockDuration(d time.Duration) ExecutorOption {
	return func(eos *executorOptions) { eos.lockDuration = d }
}

func WithRenewInterval(d time.Duration) ExecutorOption {
	return func(eos *executorOptions) { eos.renewInterval = d }
}

func WithNoWait(w bool) ExecutorOption {
	return func(eos *executorOptions) { eos.noWait = w }
}

// WithTracer creates a lock.execute span around each execution, covering
// the acquisition of the lock, the task and the release. The task runs with
// a context carrying the span. A lock.lost event is added when the lease is
// lost while the task runs.
//
// A NoWait execution skipped because the lock is already acquired is not
// flagged as an error, lock.acquired is false.
func WithTracer(t tracing.Tracer) ExecutorOption {
	return func(eos *executorOptions) { eos.tracing.Tracer = t }
}

type Executor struct {
	tw *TaskWrapper
	t  Task
}

func NewExecutor(l lock.Lock, t Task, opts ...ExecutorOption) *Executor {
	return &Executor{t: t, tw: NewTaskWrapper(l, opts...)}
}

func (e *Executor) Execute(ctx context.Context) error {
	return e.tw.Execute(ctx, e.t)
}
