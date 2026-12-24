# Testing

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

## Load testing

`e2e/` holds a k6 load test: 500 VUs, 15 requests per iteration, 60s. It needs a session cookie; see
[`e2e/README.md`](../e2e/README.md).

```bash
cd e2e && k6 run -e COOKIE="<signed session cookie>" load-test.ts
```

On a local `docker compose up`, OpenFGA, not the app, is the bottleneck: it uses several times the CPU of the app and
Postgres combined. Scale OpenFGA (or adopt the listing strategy in [Authorization](authorization.md)) before scaling the
app.
