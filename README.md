# go-service-template

A Go web service template with an API-first (OpenAPI) design, relationship-based authorization (OpenFGA), and full
observability. The example domain is a small Todo API (todo lists, and todos within them) that exercises the
patterns a real service needs: CRUD, filtered and paginated listings, sharing, and cleanup.

## Tech Stack

| Concern | Choice |
|---|---|
| HTTP | `net/http` (Go 1.22+ `ServeMux` routing). No framework. |
| API codegen | [oapi-codegen](https://github.com/oapi-codegen/oapi-codegen) strict server, from `api/openapi/todo.yaml` |
| Request validation | [kin-openapi](https://github.com/getkin/kin-openapi) via `oapi-codegen/nethttp-middleware`: the spec is enforced at the edge |
| Database | PostgreSQL via [pgx v5](https://github.com/jackc/pgx) (`pgxpool`) |
| SQL | [sqlc](https://sqlc.dev) for static queries; [squirrel](https://github.com/Masterminds/squirrel) for dynamic filter/sort queries |
| Migrations | [dbmate](https://github.com/amacneil/dbmate) |
| Authorization | [OpenFGA](https://openfga.dev) via `openfga/go-sdk` |
| Sessions | Valkey via [go-redis v9](https://github.com/redis/go-redis); HMAC-signed session cookie |
| OAuth | `golang.org/x/oauth2` (Discord) |
| Tracing/metrics | OpenTelemetry (`autoexport`, `otelhttp`, `otelpgx`, `redisotel`); metrics exported to Prometheus |
| Health | [alexliesenfeld/health](https://github.com/alexliesenfeld/health) |
| Logging | `log/slog` (JSON), with `request_id`/`trace_id`/`span_id` on every line |
| Config | [caarlos0/env](https://github.com/caarlos0/env) |
| DI | Plain constructors, wired in one place (`internal/app/app.go`) |
| Testing | `testing` + [testify](https://github.com/stretchr/testify), [testcontainers-go](https://golang.testcontainers.org) |
| Lint | [golangci-lint v2](https://golangci-lint.run) (+ gofumpt, goimports) |
| Image | Multi-stage build → `distroless/static:nonroot` |

Tool versions (oapi-codegen, sqlc, golangci-lint, govulncheck, gotestsum) are pinned in `tools/go.mod` and run with `go tool`, so the only
prerequisites are **Go** and **Docker**.

## Architecture

```
cmd/server/            entrypoint: config → logging → telemetry → app.New → Run
api/                   bundled OpenAPI spec (embedded for /swagger and request validation)
internal/
  app/                 wiring (app.go) and the HTTP router + middleware chain (router.go)
  config/              env-var config
  authn/               sessions (Valkey), signed cookies, Discord OAuth, /login /callback /logout /sessions
  core/                shared building blocks
    api/               RFC 9457 Problem Details errors + writer, pagination params, id parsing
    authorization/     AuthorizationService interface + OpenFGA implementation
    domain/            Page[T]
    repository/        error classification (ErrNotFound/…), pagination math, lock timeout
    validation/        small field-rule validator (ItemName, MinLength, …)
  platform/            infrastructure: database (pool, InTx), valkey, telemetry, logging, health, httpx
  todolist/  todo/     feature modules (see below)
  gen/                 generated code; never edit
db/                    migrations, queries (sqlc), schema dump
contracts/             multi-file OpenAPI source (bundled into api/openapi/todo.yaml)
fga/                   OpenFGA model + compose provisioner
test/integration/      end-to-end tests against real containers
```

Each feature module has the same layers:

1. **Handler** (`handler.go`): implements its part of the generated `StrictServerInterface`, maps between API
   types (`genapi.*`) and domain types, and converts service errors into `*api.Error` Problem Details.
2. **Service** (`service.go`): business logic. Runs authorization checks, owns transactions (`database.InTx`), and
   writes OpenFGA tuples inside the transaction, so a failed tuple write rolls the DB change back.
3. **Repository** (`repository.go`): sqlc queries for CRUD and squirrel for dynamic listings. Errors are classified
   into `repository.ErrNotFound`, `ErrConstraintViolation` and `ErrLockTimeout`.
4. **Domain** (`domain.go`, `validation.go`): plain types, update/apply rules and validation.

The feature handlers are composed into the single generated interface by embedding (`internal/app/router.go`):

```go
type apiServer struct {
	todoListHandler // = todolist.Handler
	todoHandler     // = todo.Handler
}
var _ genapi.StrictServerInterface = apiServer{} // compile error if an operation is unimplemented
```

### Errors

Errors are plain `(T, error)` values, translated at each layer boundary. Repositories return sentinel errors, and
services translate them into feature errors (`*todolist.NotFoundError`, `*authorization.ForbiddenError`,
`validation.Errors`, …). Each handler's `mapError` turns those into `*api.Error`. One `api.ErrorWriter` renders every
error as `application/problem+json`: handler errors, request-validation failures and panics. Unknown errors become a
500 with a generic message. The cause is logged, never returned to the client.

### SQL: sqlc plus squirrel

Most endpoints are fixed-shape CRUD and live in `db/queries/*.sql`, compiled by sqlc into typed Go
(`internal/gen/db`). sqlc reads the schema straight from `db/migrations`, so it needs **no live database** to
generate code.

Endpoints whose WHERE/ORDER BY depend on the request (search, optional filters) use squirrel instead. **`GET /todos`
is the reference example** (`internal/todo/repository.go`):

- one `sq.Sqlizer` condition is shared by the count and page queries, so they can't drift apart;
- rows scan into the sqlc-generated `db.Todo` via `pgx.RowToStructByName` (sqlc emits `db` tags), so there is one row
  type per table whichever tool built the query;
- never interpolate user input into column names; map API sort and filter fields through an allowlist.

### Transactions and locking

`database.InTx` runs a function in a transaction and rolls back if it returns an error. Updates read the row
`FOR UPDATE` under a `SET LOCAL lock_timeout` (`repository.SetLocalLockTimeout`). A lock wait that times out becomes
`ErrLockTimeout` instead of hanging a pool connection.

Paged listings run a count query and a page query in `database.InReadSnapshot`, a `REPEATABLE READ READ ONLY`
transaction. Under Postgres's default isolation each statement takes a new snapshot, so with `InTx` a write committed
between the two queries could make the total disagree with the rows.

## Authorization

Access control is relationship-based (ReBAC) via [OpenFGA](https://openfga.dev), not ownership columns in the
database. The model is defined in [`fga/authorization-model.fga`](fga/authorization-model.fga); that file is the
source of truth.

- **Relations.** Users get `owner`, `editor` or `viewer` on a `todo_list`. These compute `can_read`, `can_write` and
  `can_delete`, which todos inherit through their `parent_list` link. A todo has no relations of its own, so it
  can't be shared separately from its list. Per-todo sharing would be purely a model change: add relations to
  `type todo` and union them with the inherited ones. The service code already checks the specific resource and
  writes tuples generically.
- **404 versus 403.** `Check` returns `authorization.ErrNotFound` (→ 404) when the user has no access at all, so the
  resource's existence isn't revealed. It returns `*ForbiddenError` (→ 403) when they can read the resource but lack
  the attempted permission.
- **Transactions.** Checks run *before* the transaction opens, so a slow OpenFGA call never holds a pool connection.
  Tuple writes and deletes run *inside* it, so a failed OpenFGA write rolls back the DB change, and a resource is
  never committed without its owner tuple.
- **Consistency.** Checks use OpenFGA's default (strong) consistency, so a permission change applies on the next
  request. If you enable OpenFGA's check cache or read replicas, pass a stronger
  [`consistency`](https://openfga.dev/docs/interacting/consistency) preference where read-your-writes matters.
- **Deleting a resource.** OpenFGA has no cascade or delete-by-pattern, so `DeleteAllTuplesFor` enumerates every
  tuple that involves the resource and deletes them.
  - Deletes are chunked, at most 100 per request. The SDK doesn't return errors for non-transactional chunks, so the
    implementation checks each tuple's status itself.
  - Structural child links (`parent_list`) are deleted first and the resource's own relations last. A partial failure
    therefore never removes the caller's permission to retry.
  - This is a dual write across Postgres and OpenFGA. A total OpenFGA failure rolls the DB delete back, but a partial
    failure after the first chunk can leave the resource half-cleaned until the delete is retried. Deletes are
    idempotent, so retries converge.
- **Listing.** `GET /todo-lists` and `GET /todos` return everything the caller can read, including lists shared with
  them, through `ListResourceIDs` (OpenFGA ListObjects). This is simple, but it caps out around 1000 objects. At
  scale, keep a denormalized access index, such as a join table fed by OpenFGA's `/changes` feed, and join it into
  the normal query. The same feed is the robust fix for the partial-delete case above.
- **Store.** The store is resolved by `OPENFGA_STORENAME` for local convenience. Store names aren't unique, so set
  `OPENFGA_STOREID` in any shared environment.
- **Provisioning.** The store and model are created by the `fga-provision` service in compose, and by the
  integration-test setup. In compose, OpenFGA persists to its own `openfga` database on the shared Postgres
  (created by `db/dev/init-db.sh`), and provisioning is idempotent, so repeated `up` never creates duplicate stores.

## Observability

- **Tracing.** OpenTelemetry spans for inbound HTTP (`otelhttp`, named by route, e.g.
  `GET /api/v1/todo-lists/{list_id}`), outbound HTTP (OAuth, OpenFGA), Postgres (`otelpgx`), Valkey (`redisotel`), and
  logical `openfga.*` spans. Providers are passed explicitly, not set as OTel globals, which keeps tests isolated.
- **Metrics.** OTel metrics plus the Go runtime and process collectors, served in Prometheus format at `/metrics`.
  This includes `http_server_request_duration_seconds`, `pgxpool_*` and Valkey pool metrics.
- **Health.** `/health` pings Postgres and Valkey, and asks OpenFGA for the store's model. Results are cached for 1s.
  The service starts while any of them is down: each is connected on first use (the OpenFGA store and model are
  resolved then, and kept), and `/health` reports unready until all three answer.
- **Logs.** JSON `slog` on stdout. Each request gets an access-log line, and every line logged with a request context
  carries `request_id`, `trace_id` and `span_id`. The `X-Request-Id` header is honored if well-formed (1–128 of
  `A-Z a-z 0-9 . _ + / = -`), generated otherwise, and echoed back. The Problem Details `instance` is
  `urn:request:<id>`.

**Span export is off by default.** The template ships no tracing backend; choosing one belongs to whatever
deploys the service. Opt in with the standard env vars:

```bash
OTEL_TRACES_EXPORTER=otlp OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 make run
```

`TestRequestTracing` asserts that DB, Valkey and OpenFGA spans nest under the request's server span, and that
consecutive requests get separate traces.

## Configuration

All settings come from environment variables:

| Variable | Default |
|---|---|
| `SERVER_PORT` / `SERVER_SHUTDOWN_TIMEOUT` | `8080` / `15s` |
| `SERVER_MAX_BODY_BYTES` | `1048576` (1 MiB): the largest API request body; a larger one is a 413 |
| `LOG_LEVEL` | `INFO` |
| `CORS_ALLOWEDHOSTS` | unset: comma-separated hosts whose `http` and `https` origins may call the API, with credentials. A wildcard is refused at startup |
| `AUTHENTICATION_SESSIONCOOKIENAME` / `AUTHENTICATION_SESSIONSIGNINGKEY` | `example-cookie-id` / dev key (hex) |
| `AUTHENTICATION_OAUTH_CLIENTID` / `_CLIENTSECRET` | Discord app credentials; required, the service won't start without them |
| `AUTHENTICATION_OAUTH_CALLBACKURL` / `_POSTLOGINREDIRECTURL` | Discord app settings |
| `DATABASE_URL` / `_USER` / `_PASSWORD` / `_POOLSIZE` | `postgres://localhost:5432/todo?sslmode=disable` / `todo` / `todo` / `10` |
| `REDIS_HOST` / `_PORT` / `_PASSWORD` | `localhost` / `6379` / `valkey` |
| `OPENFGA_APIURL` / `_STORENAME` / `_STOREID` | `http://localhost:8081` / `todo` / (unset) |
| `OTEL_TRACES_EXPORTER` | `none`; `otlp` to export spans (see [Observability](#observability)) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` / `_PROTOCOL` | `http://localhost:4318` / `http/protobuf` |
| `OTEL_SERVICE_NAME` | `go-service-template` |

**Browser and service callers.** `CORS_ALLOWEDHOSTS` only decides which browser origins may read the API's responses; it
isn't access control, authentication is. Requests from other origins are still served, without CORS headers, and tools
and other services don't send `Origin` at all. Leave it unset for a service no browser calls; `.env.example` and
`compose.yaml` set the Vite dev server's origin. The session is a cookie from the Discord sign-in, which suits a web
client: a service called by other services would authenticate them another way, such as bearer tokens or mTLS, which the
template doesn't include.

Signing in needs a Discord application (Discord Developer Portal → Applications) with
`http://localhost:8080/callback` as a redirect URL. Copy `.env.example` to `.env` (git-ignored) and fill in the
credentials. Compose won't start the service without `.env`; a local run doesn't read it, so export it first:
`set -a; . ./.env; set +a`.

## Running Locally

```bash
# Dependencies: Postgres, Valkey, OpenFGA; then migrations and FGA provisioning
docker compose up db valkey dbmate openfga-migrate openfga fga-provision

make run          # app on http://localhost:8080, Swagger UI at /swagger
```

Or run everything, app included, with `docker compose up`.

## Build & Test Commands

```bash
make build             # compile everything + bin/server
make test              # unit tests (-race)
make test-integration  # integration tests (Docker: Postgres, Valkey, OpenFGA via Testcontainers)
make cover             # both, with a merged coverage profile (coverage.out) and JUnit results (junit.xml)
make lint              # golangci-lint (make lint-fix to auto-fix + format)
make vuln              # known vulnerabilities in called code (govulncheck)
make generate          # regenerate API (oapi-codegen) and DB (sqlc) code
make contracts-lint    # lint contracts/ (Docker)
make contracts-build   # bundle contracts/ → api/openapi/todo.yaml (Docker)
go test ./internal/todo -run TestApplyCompletion   # a single test
```

## Code Generation

Generated code is committed, and CI fails if it drifts.

- **API.** Edit `contracts/todo/`, then run `make contracts-build` followed by `make generate-api`. Never edit
  `api/openapi/todo.yaml` or `internal/gen/api/`.
- **DB.** Add a migration (`dbmate new <name>`), or edit `db/queries/*.sql`, then run `make generate-db`. Applying
  migrations with dbmate also re-dumps `db/schema.sql`. Commit that too.

### Migrations image

`db/Dockerfile` builds a **migrations image**: dbmate with `db/migrations/` baked in. Build and tag it alongside the
service image so each release ships its schema changes as a versioned artifact, and run it before the new service
version starts (a pre-deploy job, Helm hook or init container):

```bash
docker build -t todo-migrations db
docker run --rm -e DATABASE_URL="postgres://user:pass@host:5432/todo" todo-migrations
```

By default it waits for the database, runs `dbmate migrate --strict` (applies pending migrations in order, never
creates the database), runs as a non-root user, and skips the schema dump. Compose and CI use this image, so its
`FROM` line is the only place the dbmate image version is pinned. Compose overrides it for development: it mounts the
working tree's `db/` and writes `db/schema.sql` back after migrating. The integration tests apply the same migrations
with the dbmate Go library (versioned in `go.mod`).

## Testing

- **Unit tests** sit next to the code (`*_test.go`) and need nothing external.
- **Integration tests** (`test/integration/`, build tag `integration`) work as follows:
  - `TestMain` starts Postgres, Valkey and OpenFGA with Testcontainers once per run, applies `db/migrations` with
    dbmate (as a library), and provisions the OpenFGA store from `fga/authorization-model.fga`.
  - It then serves the fully wired app from `httptest.Server`.
  - `newClient(t, userID)` signs in by writing a session to Valkey and signing its cookie.
  - `resetDB` truncates tables between tests.
  - A stand-in for Discord's token and identity endpoints runs in the test process, so sign-in and session refresh
    are tested without Discord.
  - The tests cover CRUD, validation, pagination, cross-user isolation, viewer and editor sharing, tuple cleanup,
    chunked deletes, transaction rollback (including a failed tuple write), row locks, sign-in, refresh and logout,
    CORS, tracing and metrics.

## Load Testing

`e2e/` holds a k6 load test: 500 VUs, 15 requests per iteration, 60s. It needs a session cookie; see
[`e2e/README.md`](e2e/README.md).

```bash
cd e2e && k6 run -e COOKIE="<signed session cookie>" load-test.ts
```

On a local `docker compose up`, OpenFGA, not the app, is the bottleneck: it uses several times the CPU of the app and
Postgres combined. Scale OpenFGA (or adopt the listing strategy above) before scaling the app.

## Continuous Integration

`.github/workflows/delivery.yml` runs:

- yamllint, actionlint and the Redocly contract lint;
- golangci-lint;
- [govulncheck](https://go.dev/doc/security/vuln/) against the Go vulnerability database, reporting only
  vulnerabilities in code the server actually calls. It isn't a required check, so a newly published vulnerability
  doesn't block unrelated PRs;
- unit and integration tests, with coverage and test results uploaded to Codecov (`codecov.yml`; needs a
  `CODECOV_TOKEN` secret);
- API codegen drift: re-bundle the contracts, run oapi-codegen, then `git diff`;
- DB codegen drift: run the migrations image (schema dump) and sqlc, then `git diff`;
- image pin drift: `scripts/check-image-pins.sh`;
- Docker builds of the service and migrations images, each with a Trivy scan.

`required-pr-checks` aggregates the results for branch protection and Mergify. Dependabot covers Go modules (root and
`tools/`), Actions and Docker; it updates `go.sum` in the same PR, so no extra workflow is needed.

Merges go through a [Mergify](https://mergify.com/) merge queue (`.mergify.yml`): each PR is re-tested against the
latest `main` before it lands. Dependabot PRs that state a patch or minor update queue automatically once green; major
updates, updates without that metadata (such as compose image bumps) and all other PRs are queued with
`@mergifyio queue`. The queue needs the Mergify GitHub App installed on the repository
([GitHub Marketplace](https://github.com/marketplace/mergify)); without it, `.mergify.yml` is inert and PRs merge by
hand.

Container images are pinned in `compose.yaml` and the Dockerfiles, which Dependabot updates, and copied into the
integration tests (`test/integration/main_test.go`) and the workflow's `services:`, which it can't see.
`scripts/check-image-pins.sh` fails CI (`lint-image-pins`) when a copy's tag differs. On Dependabot PRs,
`.github/workflows/dependabot-fixups.yml` runs it with `--fix` and pushes the result to the PR branch, so CI tests the
new image. It pushes with a token stored as the Dependabot secret `DEPENDABOT_PUSH_TOKEN` (Settings → Secrets and
variables → Dependabot; a fine-grained token with **Contents: read and write** on this repo), because a push made with
the default `GITHUB_TOKEN` doesn't re-run CI. Without the secret the workflow skips with a warning; run
`scripts/check-image-pins.sh --fix` on the PR branch and push instead.

## API Behavior

A few behaviors are deliberate and worth knowing before you build on the template:

- **Schema violations return 400; business-rule violations return 422.** Requests are validated against the OpenAPI
  spec before any handler runs, so anything the schema states is a 400: a missing required field, a wrong type, a
  name that's empty or over 255 characters, an empty description. Without this, a missing field such as `completed`
  would silently decode to its zero value. A rule the schema can't express, such as uniqueness or a date relative to
  now, belongs in the service and returns 422 with `errors`. The template has none yet: the services check its field
  rules again, for callers that bypass HTTP.
- **`errors` lists what's wrong, one item per error.** Each item has a machine-readable `code` and a human-readable
  `detail`, and names its source: `pointer` (an RFC 6901 JSON Pointer into the request body; `""` is the whole body),
  `parameter` or `header`. The `ErrorItem` schema in the contract lists the codes. A 400's `detail` is `The request
  doesn't match the API specification` and its items have a fixed `detail` per code, in the service's own words: the
  validator's message, which quotes the schema, is logged, never returned. A 422's items carry the rule's own message,
  such as `Must have at most 255 characters.` from the service.
- **Paging is bounded.** `pageSize` must be 1–100 (default 20) and `page` at least 1; anything else is a 400.
- **Malformed ids are 404s.** A path id that isn't a hyphenated UUID (any case) can't name an existing resource, so it
  gets the same 404 as an unknown id. The braced, URN and unhyphenated forms are refused, so each resource has one
  URL.
- **Bodies are bounded.** A body that isn't `application/json` is a 415, and one over `SERVER_MAX_BODY_BYTES` a 413,
  whether or not it declares its length. An unset optional field (`description`) is omitted from responses.
- **Unauthenticated API calls get a 401.** Every `/api/v1` request and `GET /sessions` without a valid session gets a
  401 Problem Details, checked before the route, so an unknown path or wrong method is a 401 too. A frontend sends the
  user to `/login` itself; a redirect would take its `fetch` into Discord's login page.
- **A wrong method is a 405.** A method the path doesn't define gets a 405 Problem Details with an `Allow` header
  listing the ones it does; an unknown path is a 404.
- **Sign-in failures.** `/callback` answers 401 when the `state` doesn't match, consent was denied (`error`, no
  `code`) or Discord rejects the code, and 502 when Discord can't be reached or fails. The `oauth_state` cookie is
  cleared on every callback, since a state is single use.
- **OAuth tokens never leave the server.** `GET /sessions` returns `{userId, expiration}` only. Tokens are stored in
  Valkey with the session and refreshed automatically when it nears expiry.
- **Login is CSRF-protected.** The OAuth `state` is bound to the browser with a short-lived cookie and checked on
  `/callback`.
