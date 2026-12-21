package balancer

import (
	"context"
	"net"
	"sync"
	"sync/atomic"

	"github.com/upfluence/errors"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/discovery/peer"
	"github.com/upfluence/pkg/v2/internal/tracingutil"
	"github.com/upfluence/pkg/v2/syncutil"
)

const (
	spanDial = "balancer.dial"

	attrTarget = "balancer.target"
	attrPeer   = "balancer.peer"
)

type Dialer[T peer.Peer] struct {
	Builder Builder[T]
	Dialer  *net.Dialer
	Options GetOptions

	// Tracer creates a balancer.dial span around each dial, with the
	// address dialed as balancer.target and the one of the peer picked as
	// balancer.peer. The span is only created when the context carries a
	// parent span, nil disables tracing. Wrap the Builder with
	// discovery/balancer/tracing.WrapBuilder to trace the balancers too.
	Tracer tracing.Tracer

	dialerOnce sync.Once
	netDialer  *net.Dialer

	mu  sync.Mutex
	lds map[string]*localDialer[T]
}

func (d *Dialer[T]) dialer() *net.Dialer {
	d.dialerOnce.Do(func() {
		if d.Dialer != nil {
			d.netDialer = d.Dialer
		} else {
			d.netDialer = &net.Dialer{}
		}
	})

	return d.netDialer
}

func (d *Dialer[T]) Dial(network, addr string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, addr)
}

func (d *Dialer[T]) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()

	if d.lds == nil {
		d.lds = make(map[string]*localDialer[T])
	}

	ld, ok := d.lds[addr]

	if !ok {
		ld = &localDialer[T]{d: d, b: d.Builder.Build(addr)}
		d.lds[addr] = ld
	}
	d.mu.Unlock()

	ctx, span := tracingutil.Options{Tracer: d.Tracer}.StartSpan(ctx, spanDial)

	conn, p, err := ld.dial(ctx, network)

	if span.IsRecording() {
		span.SetAttributes(record.String(attrTarget, addr))

		if p != "" {
			span.SetAttributes(record.String(attrPeer, p))
		}
	}

	tracingutil.EndSpan(span, err)

	return conn, err
}

func (d *Dialer[T]) Close() error {
	var errs []error

	d.mu.Lock()

	for _, ld := range d.lds {
		if err := ld.close(); err != nil {
			errs = append(errs, err)
		}
	}

	d.lds = nil
	d.mu.Unlock()

	return errors.WrapErrors(errs)
}

type localDialer[T peer.Peer] struct {
	d *Dialer[T]
	b Balancer[T]

	opened atomic.Bool
	sf     syncutil.Singleflight[struct{}]
}

func (ld *localDialer[T]) open(ctx context.Context) (struct{}, error) {
	if !ld.b.IsOpen() {
		if err := ld.b.Open(ctx); err != nil {
			return struct{}{}, err
		}
	}

	ld.opened.Store(true)

	return struct{}{}, nil
}

func (ld *localDialer[T]) dial(ctx context.Context, network string) (net.Conn, string, error) {
	if !ld.opened.Load() {
		if _, _, err := ld.sf.Do(ctx, ld.open); err != nil {
			return nil, "", err //nolint:wrapcheck
		}
	}

	p, done, err := ld.b.Get(ctx, ld.d.Options)

	if err != nil {
		return nil, "", err //nolint:wrapcheck
	}

	addr := p.Addr()
	conn, err := ld.d.dialer().DialContext(ctx, network, addr)

	if err != nil {
		done(err)

		return nil, addr, err //nolint:wrapcheck
	}

	return &doneCloserConn{Conn: conn, done: done}, addr, nil
}

func (ld *localDialer[T]) close() error {
	return errors.Combine(ld.sf.Close(), ld.b.Close())
}

type doneCloserConn struct {
	net.Conn

	doneOnce sync.Once
	done     func(error)
}

func (dcc *doneCloserConn) Close() error {
	err := dcc.Conn.Close()

	dcc.doneOnce.Do(func() { dcc.done(err) })

	return err
}
