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

Tool versions (oapi-codegen, sqlc, golangci-lint, govulncheck, gotestsum) are pinned in `tools/go.mod` and run with
`go tool`, so the only prerequisites are **Go** and **Docker**.

## Layout

```
cmd/server/            entrypoint: config → logging → telemetry → app.New → Run
api/                   bundled OpenAPI spec (embedded for /swagger and request validation)
internal/
  app/                 wiring (app.go) and the HTTP router + middleware chain (router.go)
  config/              env-var config
  authn/               sessions (Redis), signed cookies, Discord OAuth, /login /callback /sessions, POST /logout
  core/                shared building blocks
    api/               RFC 9457 Problem Details errors + writer, pagination params, id parsing
    authorization/     AuthorizationService interface + OpenFGA implementation
    domain/            Page[T]
    repository/        error classification (ErrNotFound/…), pagination math, lock timeout
    validation/        small field-rule validator (ItemName, MinLength, …)
  platform/            infrastructure: database (pool, InTx), redisclient, telemetry, logging, health, httpx
  todolist/  todo/     feature modules (see docs/architecture.md)
  gen/                 generated code; never edit
db/                    migrations, queries (sqlc), schema dump
contracts/             multi-file OpenAPI source (bundled into api/openapi/todo.yaml)
fga/                   OpenFGA model + compose provisioner
test/integration/      end-to-end tests against real containers
e2e/                   k6 load test
docs/                  topic documentation (below)
```

## Running Locally

Signing in needs a Discord application (Discord Developer Portal → Applications) with `http://localhost:8080/callback`
as a redirect URL. Copy `.env.example` to `.env` (git-ignored), fill in the credentials, and set
`AUTHENTICATION_SESSIONSIGNINGKEY` to a new key from `openssl rand -hex 32`. Compose won't start the service without
`.env`; a local run doesn't read it, so export it first: `set -a; . ./.env; set +a`.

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

## Configuration

All settings come from environment variables:

| Variable | Default |
|---|---|
| `SERVER_PORT` / `SERVER_SHUTDOWN_TIMEOUT` | `8080` / `15s` |
| `SERVER_MAX_BODY_BYTES` | `1048576` (1 MiB): the largest API request body; a larger one is a 413 |
| `LOG_LEVEL` | `INFO` |
| `CORS_ALLOWEDHOSTS` | unset: comma-separated hosts whose `http` and `https` origins may call the API, with credentials. A wildcard is refused at startup |
| `AUTHENTICATION_SESSIONCOOKIENAME` | `example-cookie-id` |
| `AUTHENTICATION_SESSIONSIGNINGKEY` | required: the hex key that signs session cookies, at least 32 bytes (generate one with `openssl rand -hex 32`); the service won't start without it |
| `AUTHENTICATION_OAUTH_CLIENTID` / `_CLIENTSECRET` | Discord app credentials; required, the service won't start without them |
| `AUTHENTICATION_OAUTH_CALLBACKURL` / `_POSTLOGINREDIRECTURL` | Discord app settings |
| `DATABASE_URL` / `_USER` / `_PASSWORD` / `_POOLSIZE` | `postgres://localhost:5432/todo?sslmode=disable` / `todo` / `todo` / `10` |
| `DATABASE_STATEMENTTIMEOUT` | `30s`: Postgres `statement_timeout` on every pooled connection; a statement that runs longer is cancelled and the call fails (a request gets a 500, and the cause is logged) |
| `REDIS_HOST` / `_PORT` / `_PASSWORD` | `localhost` / `6379` / `valkey` |
| `OPENFGA_APIURL` / `_STORENAME` / `_STOREID` | `http://localhost:8081` / `todo` / (unset) |
| `JOBS_WORKERS` | `2` (`0` runs no [background jobs](docs/background-jobs.md)) |
| `JOBS_RETENTION` | `336h`: how long a dead or orphaned job is kept (14 days) |
| `JOBS_POLL_INTERVAL` | `1s`: how long an idle job worker waits before looking again |
| `IDEMPOTENCY_TTL` | `24h`: how long an `Idempotency-Key` is remembered; a retry after this creates again |
| `OTEL_TRACES_EXPORTER` | `none`; `otlp` to export spans (see [Observability](docs/observability.md)) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` / `_PROTOCOL` | `http://localhost:4318` / `http/protobuf` |
| `OTEL_SERVICE_NAME` | `go-service-template` |

**Browser and service callers.** `CORS_ALLOWEDHOSTS` only decides which browser origins may read the API's responses; it
isn't access control, authentication is. Requests from other origins are still served, without CORS headers, and tools
and other services don't send `Origin` at all. Leave it unset for a service no browser calls; `.env.example` and
`compose.yaml` set the Vite dev server's origin. The session is a cookie from the Discord sign-in, which suits a web
client: a service called by other services would authenticate them another way, such as bearer tokens or mTLS, which the
template doesn't include.

## API at a glance

Every error is RFC 9457 Problem Details (`application/problem+json`). A few behaviors are deliberate and worth knowing
before you build on the template; the error items, request validation and versioning rules are in [API](docs/api.md).

- **Schema violations return 400; business-rule violations return 422.** Requests are validated against the OpenAPI spec
  before any handler runs, so anything the schema states is a 400. A rule the schema can't express returns 422 with
  `errors`.
- **Retries of a create are safe with an `Idempotency-Key`.** A key reused for a different request is a 422
  (`idempotency-key-reused`), and one that's empty or over 255 characters a 400; see [Idempotency
  keys](docs/idempotency.md).
- **Changes can be conditional.** `PUT` and `DELETE` take an optional `If-Match`; a stale one is a 412
  (`precondition-failed`), and one that isn't `*` or a list of entity tags a 400. See [Concurrent
  updates](docs/concurrency.md).
- **Paging is bounded.** `pageSize` must be 1–100 (default 20) and `page` at least 1; anything else is a 400.
- **Malformed ids are 404s.** A path id that isn't a hyphenated UUID (any case) can't name an existing resource, so it
  gets the same 404 as an unknown id. The braced, URN and unhyphenated forms are refused, so each resource has one
  URL.
- **Bodies are bounded.** A body that isn't `application/json` is a 415, and one over `SERVER_MAX_BODY_BYTES` a 413,
  whether or not it declares its length. An unset optional field (`description`) is omitted from responses.
- **Unauthenticated API calls get a 401.** Every `/api/v1` request and `GET /sessions` without a valid session gets a
  401 Problem Details, checked before the route, so an unknown path or wrong method is a 401 too. A frontend sends the
  user to `/login` itself; a redirect would take its `fetch` into Discord's login page. See
  [Authentication](docs/authentication.md).
- **A wrong method is a 405.** A method the path doesn't define gets a 405 Problem Details with an `Allow` header
  listing the ones it does; an unknown path is a 404.

## Documentation

| Doc | Covers |
|---|---|
| [Architecture](docs/architecture.md) | Feature-module layers, errors, sqlc and squirrel, transactions, where business rules live |
| [API](docs/api.md) | The contract workflow, request validation, error items, versioning |
| [Authentication](docs/authentication.md) | Discord sign-in, the session cookie, `/sessions`, logout |
| [Authorization](docs/authorization.md) | The OpenFGA model, checks, tuple cleanup, scaling the listings |
| [Background jobs](docs/background-jobs.md) | The Postgres job queue: semantics, operating it, its limits |
| [Idempotency keys](docs/idempotency.md) | Safe retries of the creates |
| [Concurrent updates](docs/concurrency.md) | Versions, `ETag` and `If-Match` |
| [Observability](docs/observability.md) | Tracing, metrics, health and logs |
| [Database](docs/database.md) | Migrations and sqlc code generation |
| [Deployment](docs/deployment.md) | The service and migrations images, health probes |
| [Testing](docs/testing.md) | Unit, integration and load tests |
| [Continuous integration](docs/ci.md) | The CI jobs, the merge queue, Dependabot and image pins |
| [Kotlin parity](docs/kotlin-parity.md) | Files shared with ktor-koin-template, and the deliberate differences |
