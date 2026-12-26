# Architecture

How the feature modules are layered, how errors and transactions flow, and where business rules live. The code layout is
in the [README](../README.md#layout).

## Layers

Each feature module (`internal/todolist`, `internal/todo`) has the same four layers:

1. **Handler** (`handler.go`) implements its part of the generated `StrictServerInterface`. It maps between the API
   types (`genapi.*`) and domain types, and turns service errors into `*api.Error` Problem Details.
2. **Service** (`service.go`) holds the business logic. It runs the authorization checks, owns the transactions
   (`database.InTx`), and writes OpenFGA tuples inside the transaction, so a failed tuple write rolls the database
   change back.
3. **Repository** (`repository.go`) runs the SQL: sqlc queries for single rows, and squirrel for dynamic listings.
4. **Domain** (`domain.go`, `validation.go`) holds plain types, the update rules and validation.

The feature handlers are combined into the single generated interface by embedding (`internal/app/router.go`). The
compiler then reports any operation that isn't implemented:

```go
type apiServer struct {
	todoListHandler // = todolist.Handler
	todoHandler     // = todo.Handler
}
var _ genapi.StrictServerInterface = apiServer{} // compile error if an operation is unimplemented
```

There's no dependency-injection framework: everything is constructed in `internal/app/app.go`.

## Errors

Errors are returned values, translated at each layer boundary:

- a repository returns sentinel errors: `repository.ErrNotFound`, `ErrConstraintViolation` and `ErrLockTimeout`;
- authorization checks and idempotency keys report their outcomes as sealed types too: a check is not found,
  forbidden or failed, and an idempotency key is reused or failed. Storage details stay opaque, so callers can't
  depend on how the job queue or the keys are stored;
- each feature has one `Error` interface listing every way its service fails: not found, forbidden, validation failed,
  idempotency key reused, precondition failed, and unexpected. The interface is sealed: an unexported method means
  only the feature's package can add a case. A service method returns this `Error`, not the general `error`, and so
  does the code it runs inside a transaction, so the compiler rejects a failure that wasn't turned into one of the
  cases;
- each handler's `mapError` turns that case into an `*api.Error`, with a type switch that lists every case. The
  `gochecksumtype` linter fails if one is missing.

One `api.ErrorWriter` writes every error as `application/problem+json`: handler errors, request-check failures and
panics. An unknown error becomes a 500 with a generic message. The cause is logged, never returned to the client.

## Transactions

- **Rollback on error.** `database.InTx` runs a function in a transaction and rolls it back if the function returns an
  error. The function's error type is the caller's, and a failed begin or commit goes through a mapper the caller
  passes, so a feature's service sees only its own `Error`.
- **Consistent pages.** A paged listing runs its count and page queries in `database.InReadSnapshot`, a
  `REPEATABLE READ READ ONLY` transaction. Under Postgres's default isolation, each statement sees its own snapshot, so
  a write committed between the two queries could make the total disagree with the rows.
- **Locks.** An update reads its row with `FOR NO KEY UPDATE` ([Concurrency](concurrency.md#how-it-works)), waiting at
  most 5 seconds for the lock (`SET LOCAL lock_timeout`, through `repository.SetLocalLockTimeout`). A wait that times
  out is `ErrLockTimeout`, and the request a 500, rather than a request holding a pool connection indefinitely.

## Business rules

Business rules live in the domain, not in SQL:

1. An update reads the row under a lock.
2. It applies the change through the domain model. For example, `forSave.apply` keeps an existing completion time.
3. It writes all of `forSave` with an explicit `UPDATE`.

Which fields may change is a domain rule, so the repository adds only the version increment and its guard ([Concurrent
updates](concurrency.md)). There's no upsert: a create is a plain `INSERT`, so an existing id is a constraint violation,
never an overwrite.

## SQL: sqlc plus squirrel

Most queries are fixed-shape and live in `db/queries/*.sql`. sqlc compiles them into typed Go (`internal/gen/db`). It
reads the schema straight from `db/migrations`, so generating code needs no live database.

Queries whose `WHERE` or `ORDER BY` depends on the request, such as search or optional filters, use squirrel instead.
`GET /todos` is the reference example (`internal/todo/repository.go`):

- the count and page queries share one `sq.Sqlizer` condition, so they can't drift apart;
- rows scan into the sqlc-generated `db.Todo` through `pgx.RowToStructByName` (sqlc emits `db` tags), so each table has
  one row type, whichever tool built the query;
- never put user input into column names; map API sort and filter fields through an allowlist.
