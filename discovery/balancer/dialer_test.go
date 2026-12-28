package balancer_test

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/errors/errtest"
	"github.com/upfluence/tracing/record"

	"github.com/upfluence/pkg/v2/discovery/balancer"
	"github.com/upfluence/pkg/v2/discovery/balancer/roundrobin"
	balancertracing "github.com/upfluence/pkg/v2/discovery/balancer/tracing"
	"github.com/upfluence/pkg/v2/discovery/resolver/static"
	"github.com/upfluence/pkg/v2/internal/tracingutil/spantest"
)

func TestDialer(t *testing.T) {
	s1 := httptest.NewServer(
		http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			io.WriteString(rw, "s1") //nolint:errcheck
		}),
	)

	s2 := httptest.NewServer(
		http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			io.WriteString(rw, "s2") //nolint:errcheck
		}),
	)

	r := static.NewResolverFromStrings(
		[]string{s1.Listener.Addr().String(), s2.Listener.Addr().String()},
	)

	d := balancer.Dialer[static.Peer]{
		Builder: balancer.ResolverBuilder[static.Peer]{
			Builder:      r,
			BalancerFunc: balancer.PolicyBalancerFunc(roundrobin.NewPolicy[static.Peer]()),
		},
	}

	defer d.Close()
	defer s1.Close()
	defer s2.Close()

	cl := http.Client{Transport: &http.Transport{DialContext: d.DialContext}}

	req, err := http.NewRequest("GET", "http://example.com/foo", http.NoBody)
	require.NoError(t, err)

	for _, want := range []string{"s1", "s2", "s1"} {
		resp, err := cl.Do(req)
		require.NoError(t, err)

		buf, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, want, string(buf))

		cl.CloseIdleConnections()
	}
}

func closeConn(t *testing.T, conn net.Conn) {
	require.NotNil(t, conn)
	assert.NoError(t, conn.Close())
}

func noConn(t *testing.T, conn net.Conn) {
	assert.Nil(t, conn)
}

func TestDialerTracing(t *testing.T) {
	var (
		s = httptest.NewServer(
			http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
		)

		addr = s.Listener.Addr().String()

		openSpan = spantest.Span(
			"balancer.open",
			spantest.SpanContext(1, 3),
			spantest.WithParent(spantest.SpanContext(1, 2)),
			spantest.WithAttributes(record.String("balancer.target", "foo")),
		)
	)

	t.Cleanup(s.Close)

	for _, tt := range []struct {
		name string

		havePeers   []string
		haveOptions balancer.GetOptions

		assertConn func(*testing.T, net.Conn)
		assertErr  errtest.ErrorAssertion
		wantSpans  []record.Span
	}{
		{
			name:       "dial",
			havePeers:  []string{addr},
			assertConn: closeConn,
			assertErr:  errtest.NoError(),
			wantSpans: []record.Span{
				spantest.Span(
					"balancer.dial",
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithAttributes(
						record.String("balancer.target", "foo"),
						record.String("balancer.peer", addr),
					),
				),
				spantest.Span(
					"balancer.get",
					spantest.SpanContext(1, 4),
					spantest.WithParent(spantest.SpanContext(1, 2)),
					spantest.WithAttributes(
						record.String("balancer.target", "foo"),
						record.Bool("balancer.no_wait", false),
						record.String("balancer.peer", addr),
					),
				),
				openSpan,
				spantest.Root(),
			},
		},
		{
			name:        "no peer available",
			haveOptions: balancer.GetOptions{NoWait: true},
			assertConn:  noConn,
			assertErr:   errtest.ErrorEqual(balancer.ErrNoPeerAvailable),
			wantSpans: []record.Span{
				spantest.Span(
					"balancer.dial",
					spantest.SpanContext(1, 2),
					spantest.WithParent(spantest.SpanContext(1, 1)),
					spantest.WithAttributes(record.String("balancer.target", "foo")),
					spantest.WithError(balancer.ErrNoPeerAvailable),
				),
				spantest.Span(
					"balancer.get",
					spantest.SpanContext(1, 4),
					spantest.WithParent(spantest.SpanContext(1, 2)),
					spantest.WithAttributes(
						record.String("balancer.target", "foo"),
						record.Bool("balancer.no_wait", true),
					),
					spantest.WithError(balancer.ErrNoPeerAvailable),
				),
				openSpan,
				spantest.Root(),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				r         = spantest.NewRecorder()
				ctx, span = spantest.ParentSpan(r.Tracer)

				d = balancer.Dialer[static.Peer]{
					Builder: balancertracing.WrapBuilder(
						balancer.ResolverBuilder[static.Peer]{
							Builder: static.NewResolverFromStrings(tt.havePeers),
							BalancerFunc: balancer.PolicyBalancerFunc(
								roundrobin.NewPolicy[static.Peer](),
							),
						},
						r.Tracer,
					),
					Options: tt.haveOptions,
					Tracer:  r.Tracer,
				}
			)

			t.Cleanup(func() { assert.NoError(t, d.Close()) })

			conn, err := d.DialContext(ctx, "tcp", "foo")

			span.End()

			tt.assertConn(t, conn)
			tt.assertErr.Assert(t, err)
			assert.Equal(t, tt.wantSpans, r.Spans())
		})
	}
}
