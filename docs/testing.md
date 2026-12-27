# Testing

The template has unit tests, integration tests against real dependencies, and a load test.

## Unit tests

Unit tests sit next to the code (`*_test.go`), use testify, and need nothing external: `make test`.

## Integration tests

Integration tests (`test/integration/`, build tag `integration`) run the whole service against real Postgres, Valkey and
OpenFGA: `make test-integration`. Docker must be running.

- **Containers.** `TestMain` starts Postgres, Valkey and OpenFGA with Testcontainers once per run. It applies
  `db/migrations` with the dbmate Go library, and creates the OpenFGA store from `fga/authorization-model.fga`.
- **Isolation.** Each subtest starts with `resetDB(t)`, which truncates the tables, or `signedIn(t)`, which also
  returns the default user's client. It builds its own data, so it can run alone and in any order.
- **Layout.** A file covers one area, such as todo lists, sessions or jobs. Each top-level test is a group: one
  endpoint or topic, such as `TestTodoListUpdate` or `TestSessionRefresh`. Each subtest is one behaviour, named as a
  sentence: `t.Run("returns 404 for an unknown list", ...)`. A table drives the subtests where cases differ only in
  their data. Names contain no `/`, which `-run` uses to separate a group from its subtests.
- **Running part of the suite.** A group, or one case in it:

  ```bash
  go test -tags integration ./test/integration -run 'TestTodoListUpdate'
  go test -tags integration ./test/integration -run 'TestTodoListUpdate/clears'
  ```
- **Full stack.** The fully wired app runs in an `httptest.Server`. `newClient(t, userID)` signs a user in by writing a
  session to Redis and signing its cookie.
- **Responses checked against the contract.** Every test client checks each `/api/v1` response against the bundled
  spec (`response_contract_test.go`): the status, the content type, the body and declared headers such as `ETag`. A
  member the spec doesn't list breaks it too. A response that breaks the contract fails the request, and so the test.
  Requests are checked at runtime, so the contract is checked in both directions. Paths the spec doesn't describe, and
  requests that match no operation (404, 405), aren't checked. `TestResponseContract` proves the check runs.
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

On a local `docker compose up`, the service's two CPUs are the first limit. By then most requests are waiting for one of
the pool's connections, so a bigger `DATABASE_POOLSIZE` shortens the slowest responses, though it doesn't raise
throughput ([Pool size](database.md#pool-size)). OpenFGA uses the most CPU in the stack;
[Authorization](authorization.md#listing) describes a listing strategy that needs less of it.
