# go-service-template

A Go web service template with an API-first (OpenAPI) design, relationship-based authorization (OpenFGA), and full
observability. The example domain is a small Todo API (todo lists, and todos within them) that exercises the patterns a
real service needs: CRUD, filtered and paginated listings, sharing, and cleanup.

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
api/                   bundled OpenAPI spec (embedded for request validation)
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

1. Create a Discord application (Discord Developer Portal → Applications) with `http://localhost:8080/callback` as a
   redirect URL.
2. Copy `.env.example` to `.env` (it's git-ignored). Fill in the Discord credentials, and set
   `AUTHENTICATION_SESSIONSIGNINGKEY` to a new key from `openssl rand -hex 32`.
3. Start the dependencies (Postgres, Valkey, OpenFGA), run the migrations and provision OpenFGA:
   ```bash
   docker compose up db valkey dbmate openfga-migrate openfga fga-provision
   ```
4. Export `.env`, which a local run doesn't read, and run the service:
   ```bash
   set -a; . ./.env; set +a
   make run
   ```
5. Open `http://localhost:8080/login` to sign in. Afterwards the browser goes to the frontend: `http://localhost:5173`,
   svelte-template's development server (`http://localhost:80/`, its container, when compose runs the service). Run
   svelte-template too; without it that page doesn't load, though the session cookie is already set.

Or run everything, the service included, with `docker compose up`. Compose won't start the service without `.env`.

The service listens on `http://localhost:8080`. Traces are recorded but exported nowhere by default;
[Observability](docs/observability.md#tracing) shows how to send them to an OTLP backend.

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

Settings come from environment variables; unset ones take the defaults.

| Variable | Default | Meaning |
|---|---|---|
| `SERVER_PORT` | `8080` | Listen port for the API, sign-in and logout |
| `SERVER_MANAGEMENT_PORT` | `9090` | Listen port for `/health/live`, `/health/ready`, `/metrics` and `/logging`; don't expose it publicly |
| `SERVER_SHUTDOWN_TIMEOUT` | `15s` | How long in-flight requests and running jobs may finish after a shutdown signal |
| `SERVER_MAX_BODY_BYTES` | `1048576` (1 MiB) | Largest API request body; a larger one is a 413 |
| `LOG_LEVEL` | `INFO` | Minimum log level at startup (`DEBUG`, `INFO`, `WARN` or `ERROR`; anything else stops startup); change it while the service runs with `/logging` on the management port |
| `DATABASE_URL` | `postgres://localhost:5432/todo?sslmode=disable` | Postgres URL, without credentials |
| `DATABASE_USER` / `DATABASE_PASSWORD` | `todo` / `todo` | Database role and password |
| `DATABASE_POOLSIZE` | `10` | Maximum pool connections; see [Pool size](docs/database.md#pool-size) |
| `DATABASE_STATEMENTTIMEOUT` | `30s` | Postgres `statement_timeout` on every pooled connection: a statement that runs longer is cancelled and the call fails (a request gets a 500, and the cause is logged) |
| `REDIS_HOST` / `REDIS_PORT` / `REDIS_PASSWORD` | `localhost` / `6379` / `valkey` | Valkey, for sessions |
| `OPENFGA_APIURL` | `http://localhost:8081` | OpenFGA's API |
| `OPENFGA_STORENAME` / `OPENFGA_STOREID` | `todo` / unset | The store; set the id in any shared environment |
| `JOBS_WORKERS` | `8` | [Background jobs](docs/background-jobs.md) this replica runs at once; `0` runs none |
| `JOBS_RETENTION` | `336h` | How long a dead or orphaned job is kept before it's purged (14 days) |
| `JOBS_POLL_INTERVAL` | `1s` | How long an idle job worker waits before looking for due jobs again |
| `IDEMPOTENCY_TTL` | `24h` | How long an `Idempotency-Key` is remembered; a retry after this creates again |
| `CORS_ALLOWEDORIGINS` | unset | Comma-separated origins that may call the API from a browser, with credentials (the session cookie), e.g. `https://app.example.com`. List `https` origins only outside development. A wildcard or a path is refused at startup |
| `AUTHENTICATION_SESSIONCOOKIENAME` | `example-cookie-id` | The session cookie's name |
| `AUTHENTICATION_SESSIONSIGNINGKEY` | required | Hex key that signs session cookies, at least 32 bytes (generate one with `openssl rand -hex 32`); the service won't start without it |
| `AUTHENTICATION_OAUTH_CLIENTID` / `_CLIENTSECRET` | required | The Discord application's credentials; the service won't start without them |
| `AUTHENTICATION_OAUTH_CALLBACKURL` | `http://localhost:8080/callback` | Where Discord sends the browser back; `https` makes the cookies `Secure` |
| `AUTHENTICATION_OAUTH_POSTLOGINREDIRECTURL` | `http://localhost:5173` | Where the browser goes after signing in |
| `OTEL_TRACES_EXPORTER` | `none` | `otlp` to export spans; see [Observability](docs/observability.md#tracing) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` / `_PROTOCOL` | `http://localhost:4318` / `http/protobuf` | The OTLP collector, and its protocol |
| `OTEL_SERVICE_NAME` | `go-service-template` | The service name on exported spans and metrics |

**Browser and service callers.**

- `CORS_ALLOWEDORIGINS` only decides which browser origins may read the API's responses. It isn't access control;
  authentication is. Requests from other origins are still served, without CORS headers, and tools and other services
  don't send `Origin` at all.
- Leave it unset for a service no browser calls. `.env.example` and `compose.yaml` set the Vite dev server's origin.
- The session is a cookie from the Discord sign-in, which suits a web client. A service called by other services would
  authenticate them another way, such as bearer tokens or mTLS, which the template doesn't include.

## API at a glance

Every error is an RFC 9457 Problem Details body (`application/problem+json`). Its `type` says what kind of error it is;
the other members and the error items are described in [API](docs/api.md#errors).

| Status | `type` (under `https://example.com/errors/`) | When |
|---|---|---|
| 400 | `bad-request` | The request doesn't match the contract: malformed JSON, a missing field, a wrong type, an unparsable parameter, a name that's empty or over 255 characters (code points, so an emoji counts once), an empty description, a `pageSize` outside 1–100, a `page` below 1, an `Idempotency-Key` that's empty or over 255 characters, or an `If-Match` that isn't `*` or a list of entity tags |
| 401 | `unauthorized` | No valid session (`Authentication required`), or sign-in failed (`/callback`: a mismatched `state`, denied consent, a code Discord rejects) |
| 403 | `forbidden` | The user can read the resource but lacks the permission: `Forbidden: missing 'can_write' on listId=<id>` |
| 404 | `not-found` | The resource doesn't exist, the user can't read it, or the id isn't a hyphenated UUID (any case): `Todo list not found: listId=<id>` |
| 405 | `bad-request` | The path doesn't define the method; the `Allow` header lists the ones it does |
| 412 | `precondition-failed` | The `If-Match` doesn't match the resource's current version (see [Concurrent updates](docs/concurrency.md)) |
| 413 | `bad-request` | The body is over `SERVER_MAX_BODY_BYTES`, whether or not it declares its length |
| 415 | `bad-request` | The body isn't `application/json` |
| 422 | `idempotency-key-reused` | The `Idempotency-Key` was already used for a different request (see [Idempotency keys](docs/idempotency.md)) |
| 422 | `unprocessable-entity` | A rule the contract can't express, such as uniqueness or a date relative to now. The template has none yet: its field rules are in the contract, and the services check them again for callers that bypass HTTP |
| 500 | `server-error` | Anything unexpected, including a panic or a lock wait that times out. The cause is logged, never returned. |
| 502 | `bad-gateway` | Discord couldn't be reached or failed during sign-in (`/callback`) |

- **Sessions.** A request to `/api/v1` or `/sessions` without a valid session gets a 401, before routing. The service
  never redirects to `/login`; a frontend sends the user there itself ([Authentication](docs/authentication.md)).
- **Request ids.** Every response carries `X-Request-Id`. It's the client's, if the client sent a well-formed one (1–128
  of `A-Z a-z 0-9 . _ + / = -`), and a generated one otherwise. Log lines written during the request carry it too.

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
| [Database](docs/database.md) | Migrations, sqlc code generation, changing the schema safely, pool size |
| [Deployment](docs/deployment.md) | The service and migrations images, shutdown, ports, health probes, limits and timeouts |
| [Testing](docs/testing.md) | Unit, integration and load tests |
| [Continuous integration](docs/ci.md) | The CI jobs, the merge queue, Dependabot and image pins |
| [Customizing](docs/customizing.md) | Renaming the template, replacing the example API, adding a feature module |

It's one of a set of templates built on the same foundations; see
[templates](https://github.com/wduncanfraser/templates).
