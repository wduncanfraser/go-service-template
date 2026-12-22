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
| `detail` of a 400 for a malformed body or query | The validator's message, including the schema | The parser's message (a missing field names the generated class); paging has its own messages | Planned: the service's own messages and field names |
| Wrong method on an API path | 404 Problem (`No route for …`) | 405, empty body | Planned: 405 Problem with an `Allow` header |
| Wrong method or unknown API path without a session | 302 to `/login` | 405 or 404, without checking the session | Planned: 401 Problem for every unauthenticated API call |
| Request body that isn't JSON | 400 Problem | 415 Problem | Planned: 415 Problem |
| `description` not set | `"description": null` | field omitted | Planned: omitted |
| `name` length limit | counted in characters | counted in UTF-16 units (an emoji counts 2) | Planned: characters |
| Path UUID without hyphens, in braces or as `urn:uuid:` | accepted | 404 | Planned: canonical form only |
| Incoming `X-Request-Id` kept | up to 64 of `[A-Za-z0-9._-]` | any length of `[a-z0-9+/=-]` | Planned: one rule in all templates |
| Request from a disallowed CORS origin | served without CORS headers | 403 | Planned: served without CORS headers |
| `/callback` without `code` | 401 Problem | redirects to Discord again | Planned: 401 Problem |
| `oauth_state` cookie after a state mismatch | kept | cleared | Planned: cleared on every callback |
| OAuth client id or secret unset | starts | fails at startup | Planned: fails at startup |

Behaviors that intentionally match:

- a malformed path UUID returns 404;
- an unauthenticated call to an existing API route gets a 302 to `/login`;
- Problem Details have the same `type` URIs, and the same messages for 401, 403, 404, 422 and 500;
- `pageSize` outside 1–100 or `page` < 1 returns 400;
- authorization checks run before the transaction opens, and tuple writes happen inside it;
- the OAuth `state` is bound to the browser by an `oauth_state` cookie and verified before the token exchange;
- a failed OAuth callback (bad `state`, failed token exchange) returns a 401 Problem Details;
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
