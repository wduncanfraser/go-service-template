package httpx

import (
	"net"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

const (
	clientTimeout = 30 * time.Second
	// Go's default transport keeps only 2 idle connections per host. Under load, a hot dependency
	// such as OpenFGA (several calls per API request) would churn connections and pile up sockets in
	// TIME_WAIT, so keep a pool sized for real concurrency.
	maxIdleConnsPerHost = 100
	maxIdleConns        = 200
	idleConnTimeout     = 90 * time.Second
	dialTimeout         = 5 * time.Second
	tlsHandshakeTimeout = 5 * time.Second
)

// NewClient returns the shared outbound HTTP client (Discord OAuth, OpenFGA). Every request gets a
// client span and propagates trace context downstream.
func NewClient(tel *telemetry.Telemetry) *http.Client {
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
			otelhttp.WithPropagators(tel.Propagator),
		),
	}
}
