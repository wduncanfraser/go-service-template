// Package telemetry builds the OpenTelemetry tracer and meter providers.
//
// Tracing is configured from the standard OTEL_* environment variables (OTEL_SERVICE_NAME,
// OTEL_TRACES_SAMPLER, OTEL_EXPORTER_OTLP_ENDPOINT, ...). Span export is OFF by default: this
// template ships no tracing backend, so spans are created (and trace ids reach the logs) but are
// dropped until you set OTEL_TRACES_EXPORTER=otlp and OTEL_EXPORTER_OTLP_ENDPOINT.
//
// Metrics go through the OpenTelemetry metrics API and are exposed in Prometheus format on /metrics.
//
// The providers are deliberately not registered as the process-global OpenTelemetry instance: they
// are passed explicitly to every instrumentation (HTTP server and client, pgx, go-redis, OpenFGA), so
// integration tests can substitute in-memory providers without global-state conflicts.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/contrib/propagators/autoprop"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// InstrumentationScope names the tracer for spans this application creates by hand.
const InstrumentationScope = "github.com/wduncanfraser/go-service-template"

// DefaultServiceName is used when OTEL_SERVICE_NAME is not set.
const DefaultServiceName = "go-service-template"

// Telemetry holds the providers every instrumented component is built from.
type Telemetry struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
	Propagator     propagation.TextMapPropagator
	registry       *prometheus.Registry
	shutdown       []func(context.Context) error
}

// New builds providers from the OTEL_* environment, with trace export defaulting to "none".
func New(ctx context.Context) (*Telemetry, error) {
	res, err := resource.New(ctx,
		// Later options override earlier ones, so OTEL_SERVICE_NAME/OTEL_RESOURCE_ATTRIBUTES win.
		resource.WithAttributes(semconv.ServiceName(DefaultServiceName)),
		resource.WithFromEnv(),
		resource.WithTelemetrySDK(),
	)
	if err != nil {
		return nil, fmt.Errorf("build otel resource: %w", err)
	}

	exporter, err := autoexport.NewSpanExporter(ctx, autoexport.WithFallbackSpanExporter(noneSpanExporter))
	if err != nil {
		return nil, fmt.Errorf("build span exporter: %w", err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(res))

	t, err := newWithTracerProvider(tp, res)
	if err != nil {
		return nil, err
	}
	t.shutdown = append(t.shutdown, tp.Shutdown)
	return t, nil
}

// NewForTest returns providers with a no-op tracer (or the given one) and real Prometheus metrics.
func NewForTest(tp trace.TracerProvider) (*Telemetry, error) {
	if tp == nil {
		tp = tracenoop.NewTracerProvider()
	}
	return newWithTracerProvider(tp, resource.Default())
}

func newWithTracerProvider(tp trace.TracerProvider, res *resource.Resource) (*Telemetry, error) {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	metricExporter, err := otelprom.New(otelprom.WithRegisterer(registry))
	if err != nil {
		return nil, fmt.Errorf("build prometheus exporter: %w", err)
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricExporter), sdkmetric.WithResource(res))

	return &Telemetry{
		TracerProvider: tp,
		MeterProvider:  mp,
		Propagator:     autoprop.NewTextMapPropagator(),
		registry:       registry,
		shutdown:       []func(context.Context) error{mp.Shutdown},
	}, nil
}

// Tracer returns the tracer for hand-rolled application spans.
func (t *Telemetry) Tracer() trace.Tracer {
	return t.TracerProvider.Tracer(InstrumentationScope)
}

// MetricsHandler serves the Prometheus scrape endpoint.
func (t *Telemetry) MetricsHandler() http.Handler {
	return promhttp.HandlerFor(t.registry, promhttp.HandlerOpts{})
}

// Shutdown flushes and stops the providers.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	var errs []error
	for _, fn := range t.shutdown {
		errs = append(errs, fn(ctx))
	}
	return errors.Join(errs...)
}

// noneSpanExporter is the fallback when OTEL_TRACES_EXPORTER is unset: export nothing.
func noneSpanExporter(ctx context.Context) (sdktrace.SpanExporter, error) {
	return noopExporter{}, nil
}

type noopExporter struct{}

func (noopExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error { return nil }
func (noopExporter) Shutdown(context.Context) error                             { return nil }
