# Deployment

The two images a release ships, and how to probe the service.

## Service image

The `Dockerfile` is a multi-stage build: the server is compiled statically and copied onto `distroless/static:nonroot`,
so the image has no shell and runs as a non-root user.

## Migrations image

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

## Health probes

Point the `livenessProbe` at `/health/live`, and the `readinessProbe` (and a `startupProbe`, if you use one) at
`/health/ready`. A Postgres, Redis or OpenFGA outage then takes replicas out of the load balancer instead of restarting
them, which wouldn't bring the dependency back. Queries are bounded too (`DATABASE_STATEMENTTIMEOUT` in
[Configuration](../README.md#configuration)), so a stalled one fails and gives its connection back, and a wait for a
connection ends with the request: when the client goes away, or a job run's timeout passes. A statement that's long by
design, such as a backfill run as a job, raises its own limit inside its transaction
(`SET LOCAL statement_timeout = '10min'`) instead of loosening the default for every request.
