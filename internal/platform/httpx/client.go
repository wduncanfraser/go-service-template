package httpx

import (
	"net"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/propagation"

	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

const (
	clientTimeout = 10 * time.Second
	// Go's default transport keeps only 2 idle connections per host. Under load, a hot dependency
	// such as OpenFGA (several calls per API request) would churn connections and pile up sockets in
	// TIME_WAIT, so keep a pool sized for real concurrency.
	maxIdleConnsPerHost = 100
	maxIdleConns        = 200
	idleConnTimeout     = 90 * time.Second
	dialTimeout         = 5 * time.Second
	tlsHandshakeTimeout = 5 * time.Second
)

// NewClient returns the outbound HTTP client for the service's own dependencies (OpenFGA). Every request gets a client
// span and carries the trace context, so the dependency's own spans can join the caller's trace.
func NewClient(tel *telemetry.Telemetry) *http.Client {
	return newClient(tel, tel.Propagator)
}

// NewExternalClient returns the outbound HTTP client for third parties (Discord OAuth). Every request gets a client
// span but carries no trace context: a third party has no use for the service's trace ids or baggage.
func NewExternalClient(tel *telemetry.Telemetry) *http.Client {
	return newClient(tel, propagation.NewCompositeTextMapPropagator())
}

func newClient(tel *telemetry.Telemetry, propagator propagation.TextMapPropagator) *http.Client {
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        maxIdleConns,
		MaxIdleConnsPerHost: maxIdleConnsPerHost,
		IdleConnTimeout:     idleConnTimeout,
		TLSHandshakeTimeout: tlsHandshakeTimeout,
	}
	return &http.Client{
		Timeout: clientTimeout,
		Transport: otelhttp.NewTransport(transport,
			otelhttp.WithTracerProvider(tel.TracerProvider),
			otelhttp.WithMeterProvider(tel.MeterProvider),
			otelhttp.WithPropagators(propagator),
		),
	}
}
