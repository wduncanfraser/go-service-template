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
  authn/               sessions (Redis), signed cookies, Discord OAuth, /login /callback /sessions, POST /logout
  core/                shared building blocks
    api/               RFC 9457 Problem Details errors + writer, pagination params, id parsing
    authorization/     AuthorizationService interface + OpenFGA implementation
    domain/            Page[T]
    repository/        error classification (ErrNotFound/…), pagination math, lock timeout
    validation/        small field-rule validator (ItemName, MinLength, …)
  platform/            infrastructure: database (pool, InTx), redisclient, telemetry, logging, health, httpx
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

Business rules live in the domain, not in SQL. An update applies the change to the row it read through the domain model
(`forSave.apply`, which keeps an existing completion time), then writes all of `forSave` with an explicit `UPDATE`,
guarded by the version read (see [Concurrent updates](#concurrent-updates)). Which fields may change is the domain's
rule: the repository adds only the version increment and its guard. There's no upsert: a create is a plain `INSERT`, so
an existing id is a constraint violation rather than an overwrite.

Paged listings run a count query and a page query in `database.InReadSnapshot`, a `REPEATABLE READ READ ONLY`
transaction. Under Postgres's default isolation each statement takes a new snapshot, so with `InTx` a write committed
between the two queries could make the total disagree with the rows.

## Authorization

Access control is relationship-based (ReBAC) via [OpenFGA](https://openfga.dev), not ownership columns in the
database. The model is defined in [`fga/authorization-model.fga`](fga/authorization-model.fga); that file is the
source of truth.

- **Relations.** Users get `owner`, `editor` or `viewer` on a `todo_list`. These compute `can_read`, `can_write` and
  `can_delete`, which todos inherit through their `parent_list` link. A todo has no relations of its own, so it
  can't be shared separately from its list. Per-todo sharing would be mostly a model change: add relations to
  `type todo` and union them with the inherited ones. The service code already checks the specific resource and
  writes tuples generically. One gap remains: deleting a list removes its todos through the database cascade, and
  tuple cleanup runs for the list only, so the todos' own relations would be left behind.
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
  - The links pointing at the resource (a list's todos' `parent_list`) are deleted first and the resource's own
    relations last. Which links point at a type comes from the authorization model (every relation that may directly
    relate it, wildcards aside), so a relation added to `fga/authorization-model.fga` is cleaned up without code
    changes.
  - Two limits: tuples written through a relation a newer model removed aren't found, and only one level is cleaned,
    so resources the database cascade removes with this one (a list's todos) keep their own tuples apart from their
    links to it. Today a todo has none.
  - Postgres and OpenFGA aren't one transaction, so the cleanup doesn't run in the request. The delete commits the row
    removal together with a [background job](#background-jobs) (`authorization.delete_tuples`), which runs
    `DeleteAllTuplesFor` after commit and retries it until it succeeds (it's idempotent). Until then the leftover
    tuples are harmless: listings only return resources whose rows exist, and a check on a deleted resource is a 404.
- **Listing.** `GET /todo-lists` and `GET /todos` return everything the caller can read, including lists shared with
  them, through `ListResourceIDs` (OpenFGA ListObjects). This is simple, but it caps out around 1000 objects. At
  scale, keep a denormalized access index, such as a join table fed by OpenFGA's `/changes` feed, and join it into
  the normal query.
- **Store.** The store is resolved by `OPENFGA_STORENAME` for local convenience. Store names aren't unique, so set
  `OPENFGA_STOREID` in any shared environment.
- **Provisioning.** The store and model are created by the `fga-provision` service in compose, and by the
  integration-test setup. In compose, OpenFGA persists to its own `openfga` database on the shared Postgres
  (created by `db/dev/init-db.sh`), and provisioning is idempotent, so repeated `up` never creates duplicate stores.

## Background jobs

Work that must happen after a commit, or on a schedule, runs as a job: a row in the `job` table, run by workers in the
service itself (`internal/platform/jobs`). A service enqueues a job with `jobs.Enqueue(ctx, tx, kind, payload)` inside
its own transaction, so the job exists only if the transaction commits: no window where the change is saved but its
follow-up is lost.

- **Job kinds.** A handler's `jobs.Kind` names the kind and sets how its jobs run: `MaxAttempts` (default 20, written
  into each job's row at enqueue) and `Timeout` (default 4 minutes). These belong to the kind, not the deployment, so
  they're code, not configuration.
- **At least once.** A worker claims a due job with a lease (`FOR UPDATE SKIP LOCKED`, so workers never claim the same
  job), runs it, and deletes it. The lease is the longest handler timeout plus a minute, so a run always times out
  before its job can be reclaimed. A worker that stops mid-run leaves the job to be reclaimed once the lease passes,
  so a handler can run more than once and must be idempotent.
- **Retries.** A failed job is retried after 2^attempts seconds (at most an hour, with jitter). After its kind's
  `MaxAttempts` it's dead: kept, with its `last_error`, for inspection, and never claimed again. With the one-hour
  cap, 20 attempts span about 5–9 hours; `authorization.delete_tuples` has 100, about 2–4 days, to outlast a long
  OpenFGA outage.
- **Recurring jobs.** A handler with an `Interval` is recurring: it has a single row (`unique_key` = its kind), created
  at startup if absent, which the worker reschedules after each run, failed or not. Since a claim is exclusive, it
  runs once across all replicas, with no leader election.
- **Removing a job kind.** Delete its handler. Workers only claim kinds they handle, so its rows go untouched, and the
  hourly `jobs.purge_dead` job deletes them once they've been untouched for `JOBS_RETENTION` (14 days by default), as
  it does dead jobs. The wait
  keeps a rolling deploy or a rollback from losing jobs the other version still runs. To remove a schedule's row at
  once, add a migration: `DELETE FROM job WHERE unique_key = '<kind>'`.
- **Workers.** `JOBS_WORKERS` (default 2) jobs run at once per replica. `0` runs none, so some replicas can serve only
  requests; enqueueing still works. An idle worker looks for due jobs every `JOBS_POLL_INTERVAL` (default `1s`). On
  shutdown, workers finish their current jobs within `SERVER_SHUTDOWN_TIMEOUT`.
- **Observability.** Each run is a `job <kind>` span (a new trace, since a job runs outside any request), counted by
  `jobs_runs_total{kind, outcome}` (`success`, `retry`, `dead`). Failures are logged with `job_id` and `job_kind`.
  Replicas running workers sample the queue every 15 seconds into gauges per kind: `jobs_due` (due and waiting for a
  worker), `jobs_dead`, and `jobs_lag_seconds` (how long the oldest due job has waited past its `run_at`). Every such
  replica reports the same values, so aggregate them with `max`, not `sum`. Alert on a growing lag (workers can't keep
  up, or none are running) and on `increase(jobs_runs_total{outcome="dead"}[5m]) > 0`.

Times come from the database (`now()`), so replicas with skewed clocks agree on what's due. Jobs today:
`authorization.delete_tuples` (see [Authorization](#authorization)), `jobs.purge_dead` and `idempotency.purge_expired`
(see [Idempotency keys](#idempotency-keys)).

### Operating jobs

Operating jobs is SQL against the `job` table. A dead job is one whose `attempts` reached `max_attempts`; there's no
separate dead-letter queue, so retrying one is an `UPDATE`:

```sql
-- Jobs by kind: how many, and how many are dead
SELECT kind, count(*), count(*) FILTER (WHERE attempts >= max_attempts) AS dead FROM job GROUP BY kind;

-- Dead jobs of a kind, with their last error
SELECT id, payload, attempts, last_error, updated_at FROM job
WHERE kind = 'authorization.delete_tuples' AND attempts >= max_attempts ORDER BY updated_at DESC;

-- Retry a dead job once its cause is fixed (drop the id condition to retry every dead job of a kind)
UPDATE job SET attempts = 0, run_at = now(), last_error = NULL
WHERE kind = 'authorization.delete_tuples' AND id = '<id>' AND attempts >= max_attempts;

-- Discard a job
DELETE FROM job WHERE id = '<id>';
```

**This queue is intentionally minimal.** It covers what a template needs: work that must follow a commit, and a few
schedules. A service whose jobs carry real business work will likely outgrow it, and should extend or replace it to suit
its use cases. Typical additions are an explicit `state` column (with `cancelled`), an error history instead of only
`last_error`, keeping completed jobs for audit, pausing a kind, versioned payloads (a job retried days later may carry
an old shape), and an admin API or UI for inspecting, retrying and discarding jobs, behind operator authorization and
with an audit trail, never under `/api/v1`. Throughput has limits too: each worker loop claims and polls on its own, so
an idle replica runs a claim query per loop each poll interval, and slow jobs can fill every slot and starve other
kinds. At scale, use one poller per replica that claims up to its free slots in one query, per-kind concurrency limits
or separate queues, and `LISTEN`/`NOTIFY` to wake idle workers on enqueue. A dedicated queue library or a message broker
may serve better than growing this one.

## Idempotency keys

The creates (`POST /api/v1/todo-lists` and `POST /api/v1/todo-lists/{list-id}/todos`) take an optional `Idempotency-Key`
header, so a client that times out can retry without creating twice. A client sends a new unique value, such as a UUID,
for each create and the same value on each retry of it.

- **Replay.** The first request with a key creates the resource. A retry with the same key and the same request gets the
  first response back, the same status and the same bytes, and creates nothing. A request without the header behaves as
  before.
- **Same request.** A request is identified by a fingerprint: the SHA-256 of its method, path and body bytes. Reusing a
  key with another body, or on another endpoint, is a 422 (`idempotency-key-reused`) whose error item names the header.
  The body is compared byte for byte, so a retry must resend the body it sent, not re-encode it: other whitespace or
  member order is a different request.
- **Scope.** Keys belong to the signed-in user: two users' identical keys don't collide.
- **Same transaction.** The key is stored in the create's own transaction (`internal/platform/idempotency`), so the key
  and the resource commit together or not at all. A request that fails (a 404, a 500, a validation error) stores
  nothing, and its key can be retried. A retry that arrives while the first request is still running waits for it to
  commit, then gets its response; the wait holds a pooled database connection.
- **Expiry.** A key is remembered for `IDEMPOTENCY_TTL` (default `24h`); after that it's new again. The hourly
  `idempotency.purge_expired` job deletes expired keys.
- **Order.** Validation and the authorization check run before the key is looked at, as for any create, so a retry after
  the user lost access to the list is a 404, not a replay.

A service makes a create idempotent by running it through `idempotency.Run` inside its transaction, with the
`idempotency.Request` its handler built from the header (`idempotency.NewRequest`); the handler answers with the stored
response (`api.StoredResponse`) when there is one.

## Concurrent updates

Todo lists and todos carry a `version`: 1 when created, and one higher after each update. Reads, updates and creates
return it in the body and as a strong `ETag` (`"3"`). The updates and deletes (`PUT` and `DELETE` on
`/api/v1/todo-lists/{list-id}` and `/api/v1/todo-lists/{list-id}/todos/{todo-id}`) take an optional `If-Match` header,
so two clients editing the same resource can't silently overwrite each other.

- **Use.** Send the `ETag` of the version the client last read (or `"<version>"` from a listing). If the resource has
  changed since, nothing is written and the response is a 412 (`precondition-failed`): read it again, reapply the
  change, and retry. `*` requires only that the resource exists. Without `If-Match` the change applies whatever the
  version, so the last write wins.
- **Comparison.** Strong (RFC 9110): a weak tag (`W/"3"`) never matches. A list of tags matches if any one does. A
  malformed header is a 400.
- **Order.** The authorization check comes first, then existence, then the version: a caller without access gets the 404
  or 403 they'd get anyway, never a 412.
- **How.** The service reads the row `FOR UPDATE`, compares its version with `If-Match`, applies the change in the
  domain, and writes it with `UPDATE ... SET version = version + 1 WHERE id = $1 AND version = $2`. The lock makes the
  comparison hold until the write; the version in the `WHERE` is a guard, so a write path that skips the lock fails (a
  500) instead of losing an update. A delete with `If-Match` reads under lock and compares the same way.
- **Creates.** A 201 carries the new resource's `ETag`. An idempotent replay carries the `ETag` of the stored body,
  which may be stale by then; using it gets a 412.

## Observability

- **Tracing.** OpenTelemetry spans for inbound HTTP (`otelhttp`, named by route, e.g.
  `GET /api/v1/todo-lists/{list_id}`), outbound HTTP (OAuth, OpenFGA), Postgres (`otelpgx`), Redis (`redisotel`), and
  logical `openfga.*` spans. Providers are passed explicitly, not set as OTel globals, which keeps tests isolated.
- **Metrics.** OTel metrics plus the Go runtime and process collectors, served in Prometheus format at `/metrics`.
  This includes `http_server_request_duration_seconds`, `pgxpool_*` and Redis pool metrics.
- **Health.** `/health/ready` pings Postgres and Redis, and asks OpenFGA for the store's model. Results are cached
  for 1s. The service starts while any of them is down: each is connected on first use (the OpenFGA store and model
  are resolved then, and kept), and `/health/ready` reports unready until all three answer. `/health/live` checks no
  dependency: it answers 200 while the process serves HTTP.
- **Kubernetes probes.** Point the `livenessProbe` at `/health/live`, and the `readinessProbe` (and a `startupProbe`, if
  you use one) at `/health/ready`. A Postgres, Redis or OpenFGA outage then takes replicas out of the load balancer
  instead of restarting them, which wouldn't bring the dependency back. Queries are bounded too
  (`DATABASE_STATEMENTTIMEOUT` in [Configuration](#configuration)), so a stalled one fails and gives its connection
  back, and a wait for a connection ends with the request: when the client goes away, or a job run's timeout passes. A
  statement that's long by design, such as a backfill run as a job, raises its own limit inside its transaction
  (`SET LOCAL statement_timeout = '10min'`) instead of loosening the default for every request.
- **Logs.** JSON `slog` on stdout. Each request gets an access-log line, and every line logged with a request context
  carries `request_id`, `trace_id` and `span_id`. The `X-Request-Id` header is honored if well-formed (1–128 of
  `A-Z a-z 0-9 . _ + / = -`), generated otherwise, and echoed back. The Problem Details `instance` is
  `urn:request:<id>`.

**Span export is off by default.** The template ships no tracing backend; choosing one belongs to whatever
deploys the service. Opt in with the standard env vars:

```bash
OTEL_TRACES_EXPORTER=otlp OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 make run
```

`TestRequestTracing` asserts that DB, Redis and OpenFGA spans nest under the request's server span, and that
consecutive requests get separate traces.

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
| `JOBS_WORKERS` | `2` (`0` runs no [background jobs](#background-jobs)) |
| `JOBS_RETENTION` | `336h`: how long a dead or orphaned job is kept (14 days) |
| `JOBS_POLL_INTERVAL` | `1s`: how long an idle job worker waits before looking again |
| `IDEMPOTENCY_TTL` | `24h`: how long an `Idempotency-Key` is remembered; a retry after this creates again |
| `OTEL_TRACES_EXPORTER` | `none`; `otlp` to export spans (see [Observability](#observability)) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` / `_PROTOCOL` | `http://localhost:4318` / `http/protobuf` |
| `OTEL_SERVICE_NAME` | `go-service-template` |

**Browser and service callers.** `CORS_ALLOWEDHOSTS` only decides which browser origins may read the API's responses; it
isn't access control, authentication is. Requests from other origins are still served, without CORS headers, and tools
and other services don't send `Origin` at all. Leave it unset for a service no browser calls; `.env.example` and
`compose.yaml` set the Vite dev server's origin. The session is a cookie from the Discord sign-in, which suits a web
client: a service called by other services would authenticate them another way, such as bearer tokens or mTLS, which the
template doesn't include.

Signing in needs a Discord application (Discord Developer Portal → Applications) with `http://localhost:8080/callback`
as a redirect URL. Copy `.env.example` to `.env` (git-ignored), fill in the credentials, and set
`AUTHENTICATION_SESSIONSIGNINGKEY` to a new key from `openssl rand -hex 32`. Compose won't start the service without
`.env`; a local run doesn't read it, so export it first: `set -a; . ./.env; set +a`.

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
  - `newClient(t, userID)` signs in by writing a session to Redis and signing its cookie.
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
- the API [breaking-change check](#api-versioning) against `main`;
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

Container images are pinned in `compose.yaml` and the Dockerfiles, which Dependabot updates (the contract tooling image
`redocly/cli` too, as a `compose.yaml` service under a `tools` profile that `docker compose up` never starts;
`contracts/lint.sh` and `contracts/build.sh` read its tag from there), and copied into the integration tests
(`test/integration/main_test.go`) and the workflow's `services:`, which it can't see. `scripts/check-image-pins.sh`
fails CI (`lint-image-pins`) when a copy's tag differs. On Dependabot PRs, `.github/workflows/dependabot-fixups.yml`
runs it with `--fix` and pushes the result to the PR branch, so CI tests the new image. It pushes with a token stored as
the Dependabot secret `DEPENDABOT_PUSH_TOKEN` (Settings → Secrets and variables → Dependabot; a fine-grained token with
**Contents: read and write** on this repo), because a push made with the default `GITHUB_TOKEN` doesn't re-run CI.
Without the secret the workflow skips with a warning; run `scripts/check-image-pins.sh --fix` on the PR branch and push
instead.

## API versioning

The API is versioned by path: `/api/v1` is the published version. Within a version, changes must be backward compatible:

- **Allowed:** new endpoints, new optional request fields and parameters, new response fields, and new enum values.
  Clients must ignore response fields they don't know and tolerate enum values they don't know.
- **Breaking:** removing or renaming anything, making a request field or parameter required, tightening a constraint (a
  shorter `maxLength`, a narrower pattern), changing a type, or removing an enum value.

CI enforces this. The `api-breaking-changes` job compares each PR's bundled contract (`api/openapi/todo.yaml`) with
`main` using [oasdiff](https://github.com/oasdiff/oasdiff), and fails on a breaking change; possible breaks it isn't
sure of are reported as warnings. To run the same check locally:

```bash
git show origin/main:api/openapi/todo.yaml > /tmp/base.yaml
docker run --rm -v /tmp:/base -v "$PWD":/spec -w /spec tufin/oasdiff \
  breaking /base/base.yaml api/openapi/todo.yaml --fail-on ERR
```

A breaking change ships as a new path version (`/api/v2`), served alongside `v1`. Mark the operations it replaces
`deprecated: true` in the contract, and have their responses carry the `Deprecation`
([RFC 9745](https://www.rfc-editor.org/rfc/rfc9745)) and `Sunset` ([RFC 8594](https://www.rfc-editor.org/rfc/rfc8594))
headers, so clients see the date `v1` goes away. Remove `v1` only after that date. That removal is the one intended
break: it's coordinated with the API's clients, and merged by a repository admin overriding the check. The template
ships no `v2` and no deprecation headers; these are the steps to follow when one is needed.

`info.version` in the contract is its semantic version: bump the minor version for an additive change and the patch
version for a documentation-only one, in the same PR.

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
- **Retries of a create are safe with an `Idempotency-Key`.** A key reused for a different request is a 422
  (`idempotency-key-reused`), and one that's empty or over 255 characters a 400; see [Idempotency
  keys](#idempotency-keys).
- **Changes can be conditional.** `PUT` and `DELETE` take an optional `If-Match`; a stale one is a 412
  (`precondition-failed`), and one that isn't `*` or a list of entity tags a 400. See [Concurrent
  updates](#concurrent-updates).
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
  Redis with the session and refreshed automatically when it nears expiry.
- **Login is CSRF-protected.** The OAuth `state` is bound to the browser with a short-lived cookie and checked on
  `/callback`.
- **Logout is a POST.** `POST /logout` deletes the session and its cookie and answers 204, with or without a session.
  It's a POST so another site can't sign a user out: `SameSite=Lax` sends the cookie on a cross-site GET navigation, not
  on a POST. A frontend calls it with `fetch` and then routes the user itself.
