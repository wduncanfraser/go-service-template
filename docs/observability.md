# Observability

The service writes logs, produces traces and metrics, and serves health endpoints. None of them needs a backend to run;
traces go nowhere until you turn export on.

## Logs

- **Format.** JSON from `log/slog` on stdout, one object per line. Each request ends with an access-log line. A request
  whose client went away before the answer is logged and counted as a 499, not as a server error.
- **Correlation.** Every line logged with a request's context carries its `request_id`, `trace_id` and `span_id`, so a
  trace leads straight to its logs and back. Log through `logger.*Context(ctx, ...)` to keep them attached.
- **Levels.** `LOG_LEVEL` sets the level at startup. `/logging` on the management port changes it while the service
  runs, without a restart that would lose the state you want to look at:

  ```sh
  curl localhost:9090/logging                                  # {"level":"INFO"}
  curl -X PUT localhost:9090/logging -d '{"level":"debug"}'    # {"level":"DEBUG"}
  ```

  There's one level for the whole process. A change applies to that replica until it restarts, and is logged at WARN
  with the old and new levels. An unknown level is a 400 and changes nothing.
- **Request ids.** The request id is the client's `X-Request-Id` if it's well-formed (1–128 of
  `A-Z a-z 0-9 . _ + / = -`), and a generated one otherwise. It's echoed back in the header, and a Problem's `instance`
  is `urn:request:<id>`.

## Tracing

Tracing uses OpenTelemetry, set up in `internal/platform/telemetry`. The tracer and meter providers are passed to the
instrumentation explicitly, not set as OpenTelemetry globals, which keeps tests isolated.

- **Inbound HTTP.** `otelhttp` creates the server span of each request, named by route (such as
  `GET /api/v1/todo-lists/{list_id}`), and continues the caller's trace if the request carries one (`traceparent`).
- **Outbound HTTP.** Client spans for the Discord sign-in and for OpenFGA.
- **Database.** Postgres queries, through `otelpgx`.
- **Redis.** Redis commands, through `redisotel`.
- **OpenFGA.** Logical `openfga.*` spans around each authorization call.
- **Trace context.** Requests to OpenFGA carry the trace context (`traceparent`), so OpenFGA's own spans can join the
  trace when it exports them. Requests to Discord don't: Discord is a third party, with no use for the service's trace
  ids or baggage.

**Export is off by default.** The template ships no tracing backend; choosing one belongs to whoever deploys the
service. Opt in with the standard variables, which `autoexport` reads:

```bash
OTEL_TRACES_EXPORTER=otlp OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 make run
```

**Sampling.** By default every request is traced (`parentbased_always_on`): its spans are recorded and, with export
on, sent. Under heavy traffic that costs CPU in the service and storage in the backend. The usual setting in production
is to keep a share of traces, chosen by trace id:

```bash
OTEL_TRACES_SAMPLER=parentbased_traceidratio
OTEL_TRACES_SAMPLER_ARG=0.1   # keep 10% of new traces
```

A request that arrives with a `traceparent` follows the caller's choice, so each trace is kept or dropped whole. A
request that isn't sampled still has a trace id in its logs and passes it on to OpenFGA; only its spans aren't recorded.

`TestRequestTracing` checks that the database, Redis and OpenFGA spans nest under the request's server span, and that
consecutive requests get separate traces.

## Metrics

Metrics are OpenTelemetry instruments plus the Go runtime and process collectors, served in Prometheus format at
`/metrics`. They include `http_server_request_duration_seconds`, `pgxpool_*` and the Redis pool's metrics, and the [job
metrics](background-jobs.md#monitoring).

`/metrics` is served on the management port (`SERVER_MANAGEMENT_PORT`, 9090), without authentication, and never on the
API's port ([Deployment](deployment.md#ports)). Probes and scrapes aren't traced or counted as HTTP requests.

## Health

Both endpoints are on the management port, like `/metrics`.

- **`/health/live`** checks no dependency: it answers 200 while the process serves HTTP. A dependency outage never gets
  the service restarted.
- **`/health/ready`** pings Postgres and Redis, and asks OpenFGA for the store's model. It answers 200 when all three
  answer and 503 otherwise, with the health library's JSON body listing each check.
- **Answers.** Each check has a 2-second timeout. Results are cached for 1 second, so a burst of probes can't hammer the
  dependencies.
- **Starting without dependencies.** The service starts while Postgres, Redis or OpenFGA is down. Each is connected on
  first use (the OpenFGA store and model are looked up then, and kept), and `/health/ready` reports unready until all
  three answer.

How to point Kubernetes probes at these is in [Deployment](deployment.md#health-probes).
