# Observability

- **Tracing.** OpenTelemetry spans for inbound HTTP (`otelhttp`, named by route, e.g.
  `GET /api/v1/todo-lists/{list_id}`), outbound HTTP (OAuth, OpenFGA), Postgres (`otelpgx`), Redis (`redisotel`), and
  logical `openfga.*` spans. Providers are passed explicitly, not set as OTel globals, which keeps tests isolated.
- **Metrics.** OTel metrics plus the Go runtime and process collectors, served in Prometheus format at `/metrics`.
  This includes `http_server_request_duration_seconds`, `pgxpool_*` and Redis pool metrics.
- **Health.** `/health/ready` pings Postgres and Redis, and asks OpenFGA for the store's model. Results are cached
  for 1s. The service starts while any of them is down: each is connected on first use (the OpenFGA store and model
  are resolved then, and kept), and `/health/ready` reports unready until all three answer. `/health/live` checks no
  dependency: it answers 200 while the process serves HTTP.
- **Logs.** JSON `slog` on stdout. Each request gets an access-log line, and every line logged with a request context
  carries `request_id`, `trace_id` and `span_id`. The `X-Request-Id` header is honored if well-formed (1–128 of
  `A-Z a-z 0-9 . _ + / = -`), generated otherwise, and echoed back. The Problem Details `instance` is
  `urn:request:<id>`.

How to probe the service on Kubernetes is in [Deployment](deployment.md#health-probes).

**Span export is off by default.** The template ships no tracing backend; choosing one belongs to whatever
deploys the service. Opt in with the standard env vars:

```bash
OTEL_TRACES_EXPORTER=otlp OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 make run
```

`TestRequestTracing` asserts that DB, Redis and OpenFGA spans nest under the request's server span, and that
consecutive requests get separate traces.
