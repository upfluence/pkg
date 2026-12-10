package balancer_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upfluence/tracing"
	"github.com/upfluence/tracing/record"
	"github.com/upfluence/tracing/tracingtest"

	"github.com/upfluence/pkg/v2/discovery/balancer"
	"github.com/upfluence/pkg/v2/discovery/balancer/roundrobin"
	balancertracing "github.com/upfluence/pkg/v2/discovery/balancer/tracing"
	"github.com/upfluence/pkg/v2/discovery/resolver/static"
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

func TestDialerTracing(t *testing.T) {
	var (
		t0 = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)

		s = httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

		addr = s.Listener.Addr().String()

		sc = func(span uint64) record.SpanContext {
			return record.SpanContext{
				TraceID:    tracingtest.TraceID(1),
				SpanID:     tracingtest.SpanID(span),
				TraceFlags: record.FlagsSampled,
			}
		}
		testSpan = func(name string, span, parent uint64, attrs ...record.Attribute) record.Span {
			s := record.Span{
				Name:        name,
				SpanContext: sc(span),
				StartTime:   t0,
				EndTime:     t0,
				Attributes:  attrs,
			}

			if parent > 0 {
				s.Parent = sc(parent)
			}

			return s
		}
	)

	defer s.Close()

	for _, tt := range []struct {
		name string

		havePeers   []string
		haveOptions balancer.GetOptions

		wantErr   error
		wantSpans []record.Span
	}{
		{
			name:      "dial",
			havePeers: []string{addr},
			wantSpans: []record.Span{
				testSpan(
					"balancer.dial",
					2,
					1,
					record.String("balancer.target", "foo"),
					record.String("balancer.peer", addr),
				),
				testSpan(
					"balancer.get",
					4,
					2,
					record.String("balancer.target", "foo"),
					record.Bool("balancer.no_wait", false),
					record.String("balancer.peer", addr),
				),
				testSpan(
					"balancer.open",
					3,
					2,
					record.String("balancer.target", "foo"),
				),
				testSpan("root", 1, 0),
			},
		},
		{
			name:        "no peer available",
			haveOptions: balancer.GetOptions{NoWait: true},
			wantErr:     balancer.ErrNoPeerAvailable,
			wantSpans: func() []record.Span {
				var (
					errorEvent = record.Event{
						Name: "exception",
						Time: t0,
						Attributes: []record.Attribute{
							record.String(
								"exception.message",
								balancer.ErrNoPeerAvailable.Error(),
							),
							record.String("exception.type", "*opaque.opaqueError"),
						},
					}
					errorStatus = record.Status{
						Code:        record.StatusError,
						Description: balancer.ErrNoPeerAvailable.Error(),
					}

					dial = testSpan(
						"balancer.dial",
						2,
						1,
						record.String("balancer.target", "foo"),
					)
					get = testSpan(
						"balancer.get",
						4,
						2,
						record.String("balancer.target", "foo"),
						record.Bool("balancer.no_wait", true),
					)
				)

				dial.Events = []record.Event{errorEvent}
				dial.Status = errorStatus
				get.Events = []record.Event{errorEvent}
				get.Status = errorStatus

				return []record.Span{
					dial,
					get,
					testSpan(
						"balancer.open",
						3,
						2,
						record.String("balancer.target", "foo"),
					),
					testSpan("root", 1, 0),
				}
			}(),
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

				d = balancer.Dialer[static.Peer]{
					Builder: balancertracing.WrapBuilder(
						balancer.ResolverBuilder[static.Peer]{
							Builder: static.NewResolverFromStrings(tt.havePeers),
							BalancerFunc: balancer.PolicyBalancerFunc(
								roundrobin.NewPolicy[static.Peer](),
							),
						},
						tracer,
					),
					Options: tt.haveOptions,
					Tracer:  tracer,
				}
			)

			defer d.Close()

			ctx, span := tracer.Start(context.Background(), "root")

			conn, err := d.DialContext(ctx, "tcp", "foo")

			span.End()

			require.ErrorIs(t, err, tt.wantErr)

			if err == nil {
				require.NoError(t, conn.Close())
			}

			assert.Equal(t, tt.wantSpans, c.Spans())
		})
	}
}
