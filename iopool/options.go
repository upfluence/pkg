package iopool

import (
	"time"

	"github.com/upfluence/stats"
	"github.com/upfluence/tracing"

	"github.com/upfluence/pkg/v2/cache/policy"
	ptime "github.com/upfluence/pkg/v2/cache/policy/time"
)

var defaultOptions = &options{
	size:     10,
	idleSize: 5,
	sc:       stats.RootScope(stats.NewStaticCollector()),
	scfn:     func(sc stats.Scope) stats.Scope { return sc },
	tracer:   tracing.NoopTracer,
}

type options struct {
	size     int
	idleSize int

	eps []policy.EvictionPolicy[uint64]

	sc   stats.Scope
	scfn func(stats.Scope) stats.Scope

	tracer    tracing.Tracer
	rootSpans bool
}

func newOptions(opts ...Option) *options {
	var o = *defaultOptions

	for _, opt := range opts {
		opt(&o)
	}

	return &o
}

func (o *options) scope() stats.Scope { return o.scfn(o.sc) }

func (o *options) evictionPolicy() policy.EvictionPolicy[uint64] {
	return policy.CombinePolicies[uint64](o.eps...)
}

type Option func(*options)

func WithIdleTimeout(d time.Duration) Option {
	return func(o *options) {
		o.eps = append(o.eps, ptime.NewIdlePolicy[uint64](d))
	}
}

func WithScope(s stats.Scope) Option {
	return func(o *options) { o.sc = s }
}

func WithStandardizedMetrics(n string) Option {
	return func(o *options) {
		o.scfn = func(sc stats.Scope) stats.Scope {
			return sc.RootScope().Scope(
				"upfluence_iopool_pool",
				map[string]string{"pool": n},
			)
		}
	}
}

// WithTracer traces Get with a pool.get span, and the creation of new
// entities with a pool.open child span. The pool.get span tells where the
// entity came from (pool.get.source: idle, wait or new), how many stale
// entities were dropped on the way (pool.get.stale) and the state of the
// pool when Get was called.
//
// The spans are only created when the context carries a parent span, see
// WithTracingRootSpans.
func WithTracer(t tracing.Tracer) Option {
	return func(o *options) { o.tracer = t }
}

// WithTracingRootSpans makes the pool create spans even when the context
// carries no parent span. By default those calls are not traced, so that
// background work does not create a trace per Get.
func WithTracingRootSpans() Option {
	return func(o *options) { o.rootSpans = true }
}

func WithMaxIdle(s int) Option {
	return func(o *options) {
		o.idleSize = s

		if s > o.size {
			o.size = s
		}
	}
}

func WithSize(s int) Option {
	return func(o *options) {
		o.size = s

		if o.idleSize > s {
			o.idleSize = s
		}
	}
}
