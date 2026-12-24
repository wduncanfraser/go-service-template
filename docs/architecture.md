# Architecture

How the feature modules are layered, how errors and transactions flow, and where business rules live. The code layout is
in the [README](../README.md#layout).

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

## Errors

Errors are plain `(T, error)` values, translated at each layer boundary. Repositories return sentinel errors, and
services translate them into feature errors (`*todolist.NotFoundError`, `*authorization.ForbiddenError`,
`validation.Errors`, …). Each handler's `mapError` turns those into `*api.Error`. One `api.ErrorWriter` renders every
error as `application/problem+json`: handler errors, request-validation failures and panics. Unknown errors become a
500 with a generic message. The cause is logged, never returned to the client.

## SQL: sqlc plus squirrel

Most endpoints are fixed-shape CRUD and live in `db/queries/*.sql`, compiled by sqlc into typed Go
(`internal/gen/db`). sqlc reads the schema straight from `db/migrations`, so it needs **no live database** to
generate code.

Endpoints whose WHERE/ORDER BY depend on the request (search, optional filters) use squirrel instead. **`GET /todos`
is the reference example** (`internal/todo/repository.go`):

- one `sq.Sqlizer` condition is shared by the count and page queries, so they can't drift apart;
- rows scan into the sqlc-generated `db.Todo` via `pgx.RowToStructByName` (sqlc emits `db` tags), so there is one row
  type per table whichever tool built the query;
- never interpolate user input into column names; map API sort and filter fields through an allowlist.

## Transactions and locking

`database.InTx` runs a function in a transaction and rolls back if it returns an error. Updates read the row
`FOR UPDATE` under a `SET LOCAL lock_timeout` (`repository.SetLocalLockTimeout`). A lock wait that times out becomes
`ErrLockTimeout` instead of hanging a pool connection.

Business rules live in the domain, not in SQL. An update applies the change to the row it read through the domain model
(`forSave.apply`, which keeps an existing completion time), then writes all of `forSave` with an explicit `UPDATE`,
guarded by the version read (see [Concurrent updates](concurrency.md)). Which fields may change is the domain's rule:
the repository adds only the version increment and its guard. There's no upsert: a create is a plain `INSERT`, so an
existing id is a constraint violation rather than an overwrite.

Paged listings run a count query and a page query in `database.InReadSnapshot`, a `REPEATABLE READ READ ONLY`
transaction. Under Postgres's default isolation each statement takes a new snapshot, so with `InTx` a write committed
between the two queries could make the total disagree with the rows.
