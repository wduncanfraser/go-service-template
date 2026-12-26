# Testing

The template has unit tests, integration tests against real dependencies, and a load test.

## Unit tests

Unit tests sit next to the code (`*_test.go`), use testify, and need nothing external: `make test`.

## Integration tests

Integration tests (`test/integration/`, build tag `integration`) run the whole service against real Postgres, Valkey and
OpenFGA: `make test-integration`. Docker must be running.

- **Containers.** `TestMain` starts Postgres, Valkey and OpenFGA with Testcontainers once per run. It applies
  `db/migrations` with the dbmate Go library, and creates the OpenFGA store from `fga/authorization-model.fga`.
- **Isolation.** Each test calls `resetDB(t)`, which truncates the tables.
- **Full stack.** The fully wired app runs in an `httptest.Server`. `newClient(t, userID)` signs a user in by writing a
  session to Redis and signing its cookie.
- **No Discord.** A stand-in for Discord's token and identity endpoints runs in the test process, so sign-in and session
  refresh run without Discord.
- **Coverage.** Create, read, update and delete; validation; paging; isolation between users; viewer and editor sharing;
  tuple cleanup and chunked deletes; rollback, including a failed tuple write; row locks; sign-in, refresh and logout;
  CORS; tracing and metrics.

## Load testing

`e2e/` holds a k6 script that runs a fixed create, read, update and delete workload (500 virtual users, 15 requests each
per iteration, for 60 seconds) and cleans up after itself. It can run each virtual user as its own user, from sessions
that `e2e/seed-sessions.sh` writes into Redis, or every virtual user as you, from your own session cookie. See
[`e2e/README.md`](../e2e/README.md).

```bash
cd e2e
SESSION_SIGNING_KEY="<hex signing key>" ./seed-sessions.sh 500
k6 run -e SESSIONS_FILE=sessions.json load-test.ts
./seed-sessions.sh --clean
```

On a local `docker compose up`, the service's two CPUs are the first limit. By then most requests are waiting for one
of the pool's connections, so a bigger `DATABASE_POOLSIZE` shortens the slowest responses, though it doesn't raise
throughput. OpenFGA uses the most CPU in the stack; [Authorization](authorization.md#listing) describes a listing
strategy that needs less of it.
