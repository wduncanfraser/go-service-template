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

Shared at runtime, not as files:

- **Environment variables:** same names and defaults (`DATABASE_*`, `REDIS_*`, `OPENFGA_*`, `AUTHENTICATION_*`,
  `CORS_ALLOWEDHOSTS`). Go adds `SERVER_PORT`, `SERVER_SHUTDOWN_TIMEOUT` and `LOG_LEVEL`.
- **Valkey session layout:** `session:<id>` and the `user:<userId>:sessions` sorted set. The cookie *encoding*
  differs (Ktor's signed format versus `<id>/<hex HMAC-SHA256>`), so a browser session doesn't carry across.
- **Compose topology:** same services, images and ports.

`db/schema.sql` is shared too, but its `Dumped from database version` header follows whichever Postgres last ran
the migrations. CI ignores that line.

## Behavioral differences

The last column says whether Kotlin should change to match; "No" marks a deliberate difference.

| Behavior | Go | Kotlin | Backport to Kotlin? |
|---|---|---|---|
| Empty `name` | 400 (spec validation at the edge) | 422 (service validation) | No: Go decodes missing fields to zero values, so it validates against the schema first; `minLength` is caught there. Missing fields are 400 in both. |

Behaviors that intentionally match:

- a malformed path UUID returns 404;
- an unauthenticated API call gets a 302 to `/login`;
- Problem Details have the same `type` URIs and messages;
- `pageSize` outside 1–100 or `page` < 1 returns 400, with the same messages;
- authorization checks run before the transaction opens, and tuple writes happen inside it;
- the OAuth `state` is bound to the browser by an `oauth_state` cookie and verified before the token exchange;
- a failed OAuth callback (bad `state`, failed token exchange) returns a 401 Problem Details;
- `GET /sessions` returns `{userId, expiration}` per session, never tokens.

When a backport lands, remove its row from the table.

## Not ported

These solve problems that only exist on the JVM stack:

- **`-Dio.ktor.internal.disable.sfg=true` and `TracingLeakNettyTest`:** a Ktor/Netty ThreadLocal leak that merges
  traces. Go passes context explicitly. `TestRequestTracing` covers the same guarantee, that consecutive requests get
  separate traces.
- **The Dependabot lockfile-regeneration workflow:** Dependabot updates `go.sum` itself. (In Kotlin that workflow
  also runs `check-image-pins.sh --fix` on Dependabot image bumps; here a failing image bump is fixed by hand.)
- **jOOQ codegen against a live database:** sqlc reads `db/migrations` directly. The CI `db-codegen` job still runs
  dbmate, to catch a migration committed without its `db/schema.sql` dump.
