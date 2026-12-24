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
per iteration, for 60 seconds) and cleans up after itself. It needs a session cookie; see
[`e2e/README.md`](../e2e/README.md).

```bash
cd e2e && k6 run -e COOKIE="<signed session cookie>" load-test.ts
```

On a local `docker compose up`, OpenFGA, not the service, is the first bottleneck: it uses several times the CPU of the
service and Postgres combined. Scale OpenFGA, or adopt the listing strategy in
[Authorization](authorization.md#listing), before scaling the service.
