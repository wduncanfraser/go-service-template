# Parity with ktor-koin-template

This template is a Go port of [ktor-koin-template](https://github.com/wduncanfraser/ktor-koin-template). Both serve the
**same API on the same database schema**, so a frontend, load test or database built against one works with the
other. This file is for people maintaining both templates. If you forked this one to build a service, delete it.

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

- **Environment variables:** same names and defaults (`SERVER_PORT`, `LOG_LEVEL`, `DATABASE_*`, `REDIS_*`,
  `OPENFGA_*`, `AUTHENTICATION_*`, `CORS_ALLOWEDHOSTS`), except that Kotlin's `DATABASE_URL` default is an R2DBC URL
  (`r2dbc:postgresql://localhost:5432/todo`). Go's shutdown setting is `SERVER_SHUTDOWN_TIMEOUT` (15s); Kotlin's are
  `KTOR_SHUTDOWN_GRACE_PERIOD` (5000 ms) and `KTOR_SHUTDOWN_TIMEOUT` (15000 ms).
- **Logs:** one JSON object per line on stdout, with `request_id` and `trace_id` on lines written during a request.
  Other field names follow each library (`slog` here, logstash-logback-encoder in Kotlin).
- **Valkey session layout:** `session:<id>` and the `user:<userId>:sessions` sorted set.
- **Database pool:** fixed size, with `DATABASE_POOLSIZE` connections as both minimum and maximum.
- **Request ids:** a generated `X-Request-Id` is 32 hex characters.
- **Session cookie:** both sign `<id>/<hex HMAC-SHA256>` with the same default key. Kotlin percent-encodes the `/` as
  `%2F` and accepts either form; Go sends and accepts only the plain `/`. A Go session works in Kotlin, but not the
  reverse.
- **Compose topology:** same services, images and ports.

`db/schema.sql` is shared too, but its `Dumped from database version` header follows whichever Postgres last ran
the migrations. CI ignores that line.

## Behavioral differences

The last column says how each difference is resolved. "Planned" names the behavior every template is moving to; "No"
marks a deliberate difference.

| Behavior | Go | Kotlin | Resolution |
|---|---|---|---|
| Empty `name` | 400 (spec validation at the edge) | 422 (service validation) | No: Go decodes missing fields to zero values, so it validates against the schema first; `minLength` is caught there. Missing fields are 400 in both. |
| A body that is valid JSON but not an object (`[]`) | item `INVALID_FORMAT` at pointer `""` | item `REQUEST_DESERIALIZATION_ERROR` at pointer `""` | No: kotlinx.serialization's message doesn't tell a wrong root type from broken JSON, and Kotlin doesn't read the library's message beyond the failing path |

Behaviors that intentionally match:

- CORS allows the `http` and `https` origins of each `CORS_ALLOWEDHOSTS` entry, with credentials, refuses a wildcard
  at startup, and serves any other origin without CORS headers;
- the service won't start without the OAuth client id and secret, but starts while Postgres is down, and `/health`
  reports unready until Postgres answers;
- a path id that isn't a hyphenated UUID (any case) returns 404;
- a body that isn't JSON is a 415 Problem, and one over `SERVER_MAX_BODY_BYTES` (1 MiB by default) a 413 Problem,
  with or without a Content-Length. The 413's `title` is the framework's status text: `Request Entity Too Large`
  here, `Payload Too Large` in Kotlin;
- `name` lengths are counted in characters, and unset optional fields are omitted from responses;
- an incoming `X-Request-Id` is kept if it's 1–128 of `A-Z a-z 0-9 . _ + / = -`;
- any `/api/v1` or `/sessions` request without a session gets a 401 Problem, checked before routing;
- a wrong method gets a 405 Problem with an `Allow` header, and an unknown path a 404 Problem;
- Problem Details have the same `type` URIs, and the same messages for 401, 403, 404, 422, 500 and 502;
- `pageSize` outside 1–100 or `page` < 1 returns 400;
- `errors` holds the contract's error items with the same codes, pointers and details: a 400's `detail` is `The request
  doesn't match the API specification` and its items' details are fixed per code; a 422's items carry the rule's
  message;
- authorization checks run before the transaction opens, and tuple writes happen inside it;
- the OAuth `state` is bound to the browser by an `oauth_state` cookie and verified before the token exchange;
- `/callback` clears the `oauth_state` cookie whatever the outcome;
- a failed OAuth callback (bad `state`, no `code`, a code Discord rejects) returns a 401 Problem Details, and a
  Discord outage or server error a 502;
- `GET /sessions` returns `{userId, expiration}` per session, never tokens.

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
