# Parity with ktor-koin-template

This template is a Go port of [ktor-koin-template](https://github.com/wduncanfraser/ktor-koin-template). Both serve the
**same API on the same database schema**, so a frontend, load test or database built against one works with the other.
This file is for people maintaining both templates. If you forked this one to build a service, delete it.

## Shared

Keep these identical in both repos. A change to one belongs in the other in the same release.

| What | Go | Kotlin |
|---|---|---|
| OpenAPI contracts | `contracts/` | `contracts/` |
| Bundled spec | `api/openapi/todo.yaml` | `src/main/resources/openapi/todo.yaml` |
| Migrations | `db/migrations/` | `db/migrations/` |
| Migrations image | `db/Dockerfile` | `db/Dockerfile` |
| Image pin drift check | `scripts/check-image-pins.sh` | `scripts/check-image-pins.sh` (only `COPIES` differs) |
| Dev DB init | `db/dev/init-db.sh` | `db/dev/init-db.sh` |
| Authorization model and provisioner | `fga/` | `fga/` |
| k6 load test and generated client | `e2e/` (README differs only in the spec path) | `e2e/` |
| Contract lint, YAML lint, Codecov config | `redocly.yaml`, `.yamlfmt.yaml`, `codecov.yml` | same files |
| Compose credentials template | `.env.example` | `.env.example` |
| Merge queue | `.mergify.yml` (only the batching comment differs) | `.mergify.yml` |
| Dependabot fixups | `.github/workflows/dependabot-fixups.yml` (image pins only) | same file, plus the lockfile |

Shared at runtime, not as files:

- **Environment variables:** same names and defaults (`SERVER_PORT`, `LOG_LEVEL`, `DATABASE_*`, `REDIS_*`, `OPENFGA_*`,
  `AUTHENTICATION_*`, `CORS_ALLOWEDHOSTS`, `JOBS_*`, `IDEMPOTENCY_TTL`), except that Kotlin's `DATABASE_URL` default is
  an R2DBC URL (`r2dbc:postgresql://localhost:5432/todo`), and that the shutdown settings differ (below).
- **Logs:** one JSON object per line on stdout, with `request_id` and `trace_id` on lines written during a request.
  Other field names follow each library (`slog` here, logstash-logback-encoder in Kotlin).
- **Background jobs:** the `job` table and its semantics.
  - Claims use `FOR UPDATE SKIP LOCKED`, with a lease of the longest handler timeout plus a minute.
  - Each kind has a timeout (default 4 minutes) and a maximum number of attempts (default 20, stored in the row).
  - Backoff is 2^attempts seconds, at most an hour, with 50–100% jitter.
  - Recurring rows are keyed by kind, and `jobs.purge_dead` runs hourly with `JOBS_RETENTION` (`336h`).
  - The kinds, their settings and their payloads are shared, so either template's workers run the other's jobs. They are
    `authorization.delete_tuples` (100 attempts) with `{"type":"<type>","id":...}`, the type as named in the
    authorization model (`todo_list`, `todo`), and the hourly `idempotency.purge_expired`.
  - The metrics are `jobs_runs_total{kind,outcome}` and the gauges `jobs_due`, `jobs_dead` and `jobs_lag_seconds`, by
    `kind` and sampled every 15 seconds.
- **Idempotency keys:** the `idempotency_key` table and its semantics.
  - Keys are scoped to the user.
  - The fingerprint is the hex SHA-256 of `METHOD path\nbody`, so either template replays the other's keys.
  - The claim, in the create's transaction, waits for a concurrent request with the same key.
  - A key reused for a different request is a 422 `idempotency-key-reused` with a `header` item.
  - Keys expire after `IDEMPOTENCY_TTL` (`24h`).
  - A replay sends the stored body as stored. A key first used on Kotlin replays Kotlin's encoding of the body, whose
    member order can differ.
- **Redis session layout:** `session:<id>` and the `user:<userId>:sessions` sorted set.
- **Database pool:** fixed size, with `DATABASE_POOLSIZE` connections as both minimum and maximum, and
  `statement_timeout` set to `DATABASE_STATEMENTTIMEOUT` (`30s`) on every connection.
- **Request ids:** a generated `X-Request-Id` is 32 hex characters.
- **Session cookie:** both sign `<id>/<hex HMAC-SHA256>` with `AUTHENTICATION_SESSIONSIGNINGKEY`. Kotlin percent-encodes
  the `/` as `%2F` and accepts either form; Go sends and accepts only the plain `/`. A Go session works in Kotlin, but
  not the reverse.
- **Compose topology:** same services, images and ports.

`db/schema.sql` is shared too, but its `Dumped from database version` header follows whichever Postgres last ran the
migrations. CI ignores that line.

## Behavioral differences

There are none at the HTTP edge: both validate requests against the bundled spec before a handler runs. Behaviors that
intentionally match:

- CORS allows the `http` and `https` origins of each `CORS_ALLOWEDHOSTS` entry, with credentials, refuses a wildcard at
  startup, and serves any other origin without CORS headers;
- the service won't start without the OAuth client id and secret, or without a session signing key of at least 32 bytes;
- it starts while Postgres, Redis or OpenFGA is down (the OpenFGA store and model are resolved on first use, and kept),
  and `/health/ready` reports unready until all three answer, while `/health/live` answers 200;
- the session cookie expires with the session, and is re-sent with the new expiry after a refresh;
- without `OPENFGA_STOREID`, the store is looked up by `OPENFGA_STORENAME`, and the lookup fails if no store, or more
  than one, has the name;
- requests to OpenFGA carry the trace context (`traceparent`), and requests to Discord don't;
- a path id that isn't a hyphenated UUID (any case) returns 404;
- a body that isn't JSON is a 415 Problem, and one over `SERVER_MAX_BODY_BYTES` (1 MiB by default) a 413 Problem, with
  or without a Content-Length. The 413's `title` is the framework's status text: `Request Entity Too Large` here,
  `Payload Too Large` in Kotlin;
- `name` lengths are counted in characters, and unset optional fields are omitted from responses;
- an incoming `X-Request-Id` is kept if it's 1–128 of `A-Z a-z 0-9 . _ + / = -`;
- any `/api/v1` or `/sessions` request without a session gets a 401 Problem, checked before routing;
- a wrong method gets a 405 Problem with an `Allow` header, and an unknown path a 404 Problem;
- Problem Details have the same `type` URIs, and the same messages for 401, 403, 404, 422, 500 and 502;
- `pageSize` outside 1–100 or `page` < 1 returns 400;
- `errors` holds the contract's error items with the same codes, pointers and details: a 400's `detail` is
  `The request doesn't match the API specification` and its items' details are fixed per code; a 422's items carry the
  rule's message;
- authorization checks run before the transaction opens, and tuple writes happen inside it;
- the OAuth `state` is bound to the browser by an `oauth_state` cookie and verified before the token exchange;
- `/callback` clears the `oauth_state` cookie whatever the outcome;
- a failed OAuth callback (bad `state`, no `code`, a code Discord rejects) returns a 401 Problem Details, and a Discord
  outage or server error a 502;
- `GET /sessions` returns `{userId, expiration}` per session, never tokens.

Differences away from the edge:

- **Shutdown settings.** Go's is `SERVER_SHUTDOWN_TIMEOUT` (`15s`), the time in-flight requests and running jobs get to
  finish. Kotlin keeps Ktor's own two settings, read by its engine in milliseconds: `KTOR_SHUTDOWN_GRACE_PERIOD` (5000)
  and `KTOR_SHUTDOWN_TIMEOUT` (15000).
- **No `DATABASE_ACQUIRETIMEOUT`.** Kotlin bounds the wait for a pool connection with that setting (`5s`); Go has none,
  because pgxpool leaves the wait to the caller's context. A request's context is cancelled when the client goes away,
  each job run has its kind's timeout, and `statement_timeout` makes a stalled query give its connection back, so a wait
  doesn't last forever. Kotlin fails a request in 5 s where Go may wait until a connection frees.

When a planned change lands in every template, remove its row from the table.

## Counterparts

Where a Kotlin piece lives in Go:

| Kotlin | Go |
|---|---|
| Koin modules (`config/Koin.kt`) | explicit construction in `internal/app/app.go` |
| StatusPages (`config/StatusPages.kt`) | `api.ErrorWriter` (`internal/core/api/problem.go`) |
| `resultTransactionCoroutine` | `database.InTx`: a returned error is the rollback signal, so no exception round-trip or tracing-context capture is needed |
| konform rules (`core/validation/CommonFieldRules.kt`) | plain rule functions in `internal/core/validation` |
| `config/detekt.yml` (5 function parameters) | `.golangci.yml` (`ctx` plus 5) |

## Not ported

These solve problems that only exist on the JVM stack:

- **`-Dio.ktor.internal.disable.sfg=true` and `TracingLeakNettyTest`:** a Ktor/Netty ThreadLocal leak that merges
  traces. Go passes context explicitly. `TestRequestTracing` covers the same guarantee, that consecutive requests get
  separate traces.
- **Lockfile regeneration in the Dependabot fixups workflow:** Dependabot updates `go.sum` itself, so Go's
  `dependabot-fixups.yml` only syncs image pins.
- **jOOQ codegen against a live database:** sqlc reads `db/migrations` directly. The CI `db-codegen` job still runs
  dbmate, to catch a migration committed without its `db/schema.sql` dump.
