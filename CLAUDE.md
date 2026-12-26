# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Build & Test Commands

```bash
make build             # go build ./... + bin/server
make test              # unit tests (-race)
make test-integration  # integration tests (requires Docker; Testcontainers: Postgres, Valkey, OpenFGA)
make cover             # unit + integration with coverage.out and junit.xml
make lint              # golangci-lint v2 (config: .golangci.yml)
make lint-fix          # auto-fix + gofumpt/goimports formatting
make vuln              # govulncheck: known vulnerabilities in called code (CI job, not required)
make generate-api      # oapi-codegen: api/openapi/todo.yaml → internal/gen/api
make generate-db       # sqlc: db/migrations + db/queries → internal/gen/db (no DB needed)
make contracts-lint    # lint OpenAPI contracts (Docker)
make contracts-build   # bundle contracts/ → api/openapi/todo.yaml (Docker)
make run               # run locally (start dependencies first)
go test ./internal/todo -run TestApplyCompletion                              # single unit test
go test -tags integration -count=1 ./test/integration -run TestSharing        # single integration test
```

Tools (oapi-codegen, sqlc, golangci-lint, govulncheck, gotestsum) are pinned in `tools/go.mod` and invoked as
`go tool -modfile=tools/go.mod <tool>`. Do not install them globally or add them to the root `go.mod`.

## Running Locally

```bash
docker compose up db valkey dbmate openfga-migrate openfga fga-provision
make run
```

Or `docker compose up` for the full stack. App on `http://localhost:8080`.

## Relationship to the other templates

This template serves the same API on the same DB schema as ktor-koin-template and rust-service-template. The
[templates](https://github.com/wduncanfraser/templates) repository's `docs/backends.md` lists what is shared
(contracts, migrations, `fga/`, `e2e/`, env vars, Redis session layout) and the deliberate differences, and its drift
check reports shared files that differ. Keep shared files byte-identical. If you change behavior covered there, update
that doc too. Don't introduce new differences casually. Comparisons with the other templates belong only in that doc:
the README, `docs/` and code comments describe this template on its own.

## Architecture

Plain `net/http` + oapi-codegen strict server + pgx/sqlc + OpenFGA + Valkey. No DI framework: everything is
constructed in `internal/app/app.go`.

### Code Generation (never edit `internal/gen/` or `api/openapi/todo.yaml`)

- **API.** The source is the multi-file spec in `contracts/todo/`. Run `make contracts-build` (rebundles) and then
  `make generate-api`. This generates `genapi.StrictServerInterface`, the request/response objects, and the models.
- **DB.** Queries live in `db/queries/*.sql`, annotated for sqlc (`-- name: X :one|:many|:exec|:execrows`), and the
  schema comes from `db/migrations`. Run `make generate-db`.
- CI fails on generated-code drift, so commit the regenerated output.
- Contract changes within `/api/v1` must be backward compatible: CI's `api-breaking-changes` job (oasdiff against
  `main`) fails on a break, and a breaking change means a new path version (`docs/api.md`, Versioning).

### Layered feature modules (`internal/todolist`, `internal/todo`)

- **`handler.go`**: implements that feature's operations of `genapi.StrictServerInterface`.
  - It maps contract types to domain types.
  - Path ids are parsed with `api.ParseID`; anything but a hyphenated UUID returns 404.
  - It returns `mapError(err)`, which converts the service's `Error` into an `*api.Error` with a type switch that
    lists every case.
  - Single-resource reads, updates and creates set the generated `ETag` response header with `api.ETag(version)`; a
    stored idempotent response sets it from its body's `version` (`api.StoredResponse`).
  - Handlers are composed into one server by embedding in `internal/app/router.go` (`apiServer`). Add new feature
    handlers there.
- **`service.go`**: business logic.
  - Validate input, then `authz.Check`, *before* opening a transaction.
  - Then `database.InTx(ctx, pool, func(tx pgx.Tx) (T, Error) {...}, unexpected)`: the callback returns the
    feature's `Error`, and a failed begin or commit goes through the mapper.
  - Every pool connection has `statement_timeout` (`DATABASE_STATEMENTTIMEOUT`); a cancelled statement fails the
    call, so a 500. There's no acquire timeout: a wait for a connection ends with the context (the request's, or a job
    handler's timeout). The worker's own queue queries have no deadline: a claim ends when shutdown starts, the
    lease and outcome writes when running jobs are aborted.
  - Tuple writes (`authz.WriteTuples`) go **inside** the transaction, so a failure rolls back the DB change. Deletes
    go the other way: enqueue an `authorization.DeleteTuplesKind` job (`jobs.Enqueue(ctx, tx, ...)`) in the
    transaction, and it deletes the tuples after commit.
  - Updates do `GetForUpdate(ctx, tx, ...)` (it takes a `pgx.Tx`, and sets `repository.SetLocalLockTimeout`), then
    `precondition.Check(current.Version)` (a `*domain.VersionPrecondition` the handler parsed from `If-Match` with
    `api.ParseIfMatch`; nil is none), then apply the change through the domain (business rules stay in the domain, not
    in SQL), then the repository's version-guarded `Update`. An unmet precondition is `domain.ErrPreconditionFailed`,
    which the service returns as its `*PreconditionFailedError` and `mapError` turns into a 412
    (`api.PreconditionFailed`). A delete with `If-Match` reads under lock and checks
    the same way, then deletes `AtVersion`.
  - Paged listings (count + page) run in `database.InReadSnapshot`, not `InTx`: under READ COMMITTED each
    statement gets its own snapshot.
- **`repository.go`**: takes `db.DBTX` (pool or tx) per call.
  - Use sqlc for fixed queries, and squirrel (`sq.StatementBuilder.PlaceholderFormat(sq.Dollar)`) for dynamic
    filters and sorting.
  - Scan squirrel results into sqlc row structs with `pgx.RowToStructByName`.
  - Share one `sq.Sqlizer` between the count and page queries.
  - Wrap every DB error with `repository.Wrap`.
  - Use `repository.ExpectOne` for `:execrows` results.
  - Writes are explicit: `Insert` for a create (an existing id is a constraint violation, never an overwrite) and
    `Update` for an update; there's no upsert. Both write every field of `forSave`: which fields may change is a domain
    rule, so `Update` adds only `version = version + 1` and its guard, `WHERE version = @version`. No row from the
    guarded update is unexpected (a 500).
- **`domain.go` / `validation.go`**: domain types, apply/update rules, and `validation.Validator` rules. Shared rules
  such as `validation.ItemName()` live in `internal/core/validation`.

### Errors

Errors are returned values, never panics. Lower layers return `(T, error)`; feature services return their sealed
`Error`.

- **Repository** returns sentinels: `repository.ErrNotFound`, `ErrConstraintViolation`, `ErrLockTimeout`.
- **Authorization**: `Check` returns a sealed `authorization.CheckError` (`//sumtype:decl`):
  - `*authorization.NotFoundError`, meaning no access at all (→ 404);
  - `*authorization.ForbiddenError`, meaning the user can read but lacks the permission (→ 403);
  - `*authorization.CheckFailedError`, an infrastructure failure (→ 500).
  The other methods can only fail one way: an error wrapping `ErrCheckFailed` / `ErrWriteFailed` (→ 500).
- **Features** each define a sealed `Error` interface (`errors.go`, `//sumtype:decl`, closed by an unexported
  method): `*NotFoundError` (todo also `*ListNotFoundError`), `*ForbiddenError`, `*ValidationError`,
  `*IdempotencyKeyReusedError`, `*PreconditionFailedError` and `*UnexpectedError` (→ 500). Service methods return
  `(T, Error)`, not `(T, error)`, and so do their transaction callbacks (`database.InTx` and `idempotency.Run` take
  the callback's error type and a mapper), so the compiler rejects a failure left unconverted anywhere in a service.
  They convert each failure where it arises: `fromCheck` (a `CheckError`), `fromIdempotency` (an `idempotency.Error`),
  `fromRepository` (where a missing row is the caller's not found) and `unexpected` (where any failure is a 500); the
  feature's `Validate` returns its `*ValidationError` as an `Error`. `fromCheck` and `fromIdempotency` are type
  switches, so a new case in either sealed type fails lint until every feature maps it. The handler's `mapError` is a
  type switch over it; golangci-lint's `gochecksumtype` fails if a case is missing, even with a `default` (as
  `exhaustive` does for enum switches). Each wrapper unwraps to its cause, so the logs and the client-went-away check
  still see it.
- **Validation** failures are `validation.Errors`, wrapped in the feature's `*ValidationError` (→ 422); each rule's
  `Failure` carries a `validation.Code`, the error item's `code`.
- **Mechanisms**: `jobs.Enqueue` returns an opaque error (`repository.Opaque`); `idempotency.Run` reports its own
  failures as a sealed `idempotency.Error` (`*KeyReusedError`, or `*UnexpectedError` with an opaque cause).
- **`api.ErrorWriter`** renders RFC 9457 Problem Details for handler errors, spec-validation failures (400) and
  panics. Anything that isn't an `*api.Error` becomes a generic 500, and its cause is logged, never returned.
- Use `errors.Is` / `errors.As`. golangci-lint's `errorlint` enforces this.

### Request pipeline (`internal/app/router.go`), outermost first

1. `otelhttp` (server span)
2. `RequestID`
3. `AccessLog`
4. `Recover` (inside the access log, so a panicked request is logged with its 500; the panic is logged with its stack)
5. CORS
6. Route tracking
7. For `/api/v1/*` only: `authn.RequireSession` (401 Problem without a session, refreshes sessions near expiry), then
   `httpx.LimitBody` (413 over `SERVER_MAX_BODY_BYTES`), then the kin-openapi request validator (415 for a non-JSON
   body), then `idempotency.FingerprintRequests` (for a request with an `Idempotency-Key`), then the generated strict
   handler

The authn routes are mounted outside `/api/v1`. `/health/live`, `/health/ready`, `/metrics` and `/logging` (the log
level: `logging.NewLevel`'s `*slog.LevelVar`, passed to `app.New`, served by `logging.LevelHandler`) are on a separate
server on `SERVER_MANAGEMENT_PORT` (9090; `newManagementRouter`, `App.ManagementHandler`), with none of the API's
middleware; the API port answers 404 on them. `Run` starts both servers and closes the management one last.

### Authorization (OpenFGA / ReBAC)

`fga/authorization-model.fga` is the source of truth. Relations are assigned on `todo_list`, and `todo` inherits them
via `parent_list`.

- `internal/core/authorization`:
  - `Service` interface, implemented by `OpenFGAService`;
  - sealed `Resource` (`TodoList`, `Todo`; `//sumtype:decl`) and `ResourceType`;
  - `Permission` (`CommonPermission`: `CanRead`/`CanWrite`/`CanDelete`);
  - sealed `Tuple` (`UserRelation`, `ResourceRelation`; `//sumtype:decl`).
- `DeleteAllTuplesFor` deletes the links pointing at the resource first and direct relations last. The links are
  derived from the pinned model by `childLinks` (`child_links.go`), from each relation's directly related user types,
  so a new relation in the model needs no code change; it cleans one level only. It deletes in chunks of 100 and
  checks per-tuple statuses, because the SDK doesn't surface non-transactional chunk errors.
- `DeleteTuplesJobHandler` (`authorization.delete_tuples`) runs `DeleteAllTuplesFor` for a deleted list or todo. A
  list delete cascades its todos in the database but cleans up tuples for the list only, so per-todo relations would
  be left behind.

### Background jobs (`internal/platform/jobs`)

A hand-rolled Postgres queue (the `job` table; queries in `db/queries/job.sql`, run only by the package's unexported
`jobRepository`). Services enqueue with `jobs.Enqueue(ctx, tx, kind, payload)` inside their `database.InTx`, so the
job commits with the change; it's the only part of the queue they use. A `jobs.Handler` runs a
`jobs.Kind`, which sets the kind's `MaxAttempts` and `Timeout` (per kind, in code; `JOBS_RETENTION`/`JOBS_POLL_INTERVAL`
are the deployment settings); pass it to `jobs.NewWorker` in `internal/app/app.go`. Handlers must be idempotent
(at-least-once: a lost lease reruns one). A non-zero `Interval` makes a kind recurring (one row, rescheduled after each
run). `App.Run` runs the workers, which sample the queue into the `jobs.due`/`jobs.dead`/`jobs.lag` gauges;
`JOBS_WORKERS=0` runs none (integration tests call `runDueJobs(t)` instead). After a failed claim a loop waits twice as
long each time, up to 30 s (`maxClaimBackoff`). Jobs run on their own context: at shutdown they get
`SERVER_SHUTDOWN_TIMEOUT`, then `App.Run` cancels the ones still running (their leases let another worker reclaim
them). `App.Close` stops waiting for borrowed pool connections after 5 s, then closes Redis and flushes telemetry.
Semantics are in `docs/background-jobs.md`.

### Idempotency keys (`internal/platform/idempotency`)

The two creates take an optional `Idempotency-Key` header. The handler builds a `*idempotency.Request` with
`idempotency.NewRequest(ctx, userID, req.Params.IdempotencyKey, http.StatusCreated, render)` (the fingerprint comes from
`FingerprintRequests`; `render` maps the created value to its contract body) and answers with
`api.StoredResponse(*out.Response)` when the outcome has one. The service runs its create through `idempotency.Run(ctx,
s.idem, tx, req, create, fromIdempotency)` inside its `database.InTx` (`s.idem` is the `*idempotency.Keys` from
`idempotency.NewKeys(ttl)`), so the key row (`idempotency_key`, read and written by the unexported
`idempotencyRepository`) commits with the resource. A key reused with a different fingerprint is
`*idempotency.KeyReusedError` → the service's `*IdempotencyKeyReusedError` → `api.IdempotencyKeyReused` (a 422 with a
`header` error item). Expiry is `IDEMPOTENCY_TTL`; `idempotency.PurgeJobHandler` (`idempotency.purge_expired`) deletes
expired rows. Semantics are in `docs/idempotency.md`.

Both packages keep the same boundary, as should any mechanism reused across features: export only what using it takes
plus the caller's transaction (`db.DBTX`), and keep the repository and its row types unexported. Their failures are
opaque (`repository.Opaque`): the message keeps the cause for the logs, but callers can't match the repository's
sentinels or pgx's types through it, only context cancellation. `idempotency.Run` wraps them in its sealed `Error`,
whose `*KeyReusedError` is the one case a caller acts on.

### Observability

- Use `internal/platform/telemetry`. Providers are injected and **not** set as OTel globals; pass `tel.TracerProvider`
  / `tel.MeterProvider` explicitly to new instrumentation.
- Export is configured by `OTEL_*` env vars through autoexport, and is off unless `OTEL_TRACES_EXPORTER` is set.
- Outbound HTTP uses `httpx.NewClient` for the service's own dependencies (OpenFGA: requests carry the trace context)
  and `httpx.NewExternalClient` for third parties (Discord: client spans, no trace context).
- Logging uses `slog` with context. Always log through `logger.*Context(ctx, ...)` so `request_id`/`trace_id` are
  attached.

### Testing

- **Unit tests** sit next to the code and use testify (`assert` / `require`). Use the table-driven style where there
  are several cases.
- **Integration tests** are in `test/integration` (`//go:build integration`):
  - shared containers and the app are started in `TestMain`;
  - a file is an area, a top-level test a group (an endpoint or topic), and a subtest one
    behaviour named as a sentence, with no `/`; at most two levels, and tables where cases differ only in data;
  - every subtest is independent: it starts with `resetDB(t)` (or `signedIn(t)`, which also returns the default
    user's client) and builds its own data with helpers such as `createList`; `-shuffle=on` checks the order;
  - `runDueJobs(t)` runs enqueued jobs; run a recurring job's handler directly, since `resetDB` deletes the schedule;
  - use `newClient(t, userID)` for an authenticated client (redirects aren't followed);
  - every client checks each `/api/v1` response against the bundled spec (`contractCheckingTransport`), so a wrong
    status, a missing `ETag` or an undocumented member fails the test; a test that must receive an off-contract
    response needs its own `http.Client`;
  - use `fgaTuples` / `grant` for OpenFGA assertions and setup;
  - use `newApp(ctx, tp)` when a test needs its own tracer provider.

### Database Migrations

dbmate: create with `dbmate new <name>`, apply with `dbmate up` (this re-dumps `db/schema.sql`). Then run
`make generate-db`.

`db/Dockerfile` is the migrations image (dbmate's static binary + baked-in migrations on distroless nonroot, no schema
dump). Its `dev` target is the upstream dbmate image, which has `pg_dump`: compose and CI's schema check use it with
`db/` mounted. The `dev` stage's `FROM` is the only dbmate image pin.

### Image pins

Image tags live in `compose.yaml` and the Dockerfiles (Dependabot-tracked; `redocly/cli`, used by `contracts/*.sh`, is a
`compose.yaml` service under the `tools` profile) and are copied into `test/integration/main_test.go` and workflow
`services:`. `scripts/check-image-pins.sh` fails CI if a copy differs; `--fix` rewrites the copies. Change a tag in
`compose.yaml`/the Dockerfile first, then run the script with `--fix`.

## Documentation

The README is the at-a-glance page: what the template is, its layout, running it, the commands, configuration and the
API's client-facing behaviors. Everything else is a topic doc under `docs/` (architecture, API, authentication,
authorization, background jobs, idempotency, concurrency, observability, database, deployment, testing, CI,
customizing), indexed at the end of the README. A new mechanism gets its own doc and an index row, not a README section;
keep the file names the same as in ktor-koin-template.

## Style

- Max line length 120 (lll). gofumpt + goimports, with the local prefix `github.com/wduncanfraser/go-service-template`.
- At most 5 parameters besides `ctx` (revive `argument-limit`).
- `//nolint` must name the linter and give a reason (nolintlint).
- `internal/core` and `internal/platform` must not import feature modules or `internal/app` (depguard).
- Exported identifiers get doc comments.
