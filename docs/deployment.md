# Deployment

A release ships two images: the service, and the migrations that must run before it. This doc covers both, and how to
point Kubernetes probes at the service.

## Service image

The `Dockerfile` is a multi-stage build. It compiles the server statically (`CGO_ENABLED=0`) and copies it onto
`distroless/static:nonroot`, so the image has no shell and runs as a non-root user.

## Migrations image

`db/Dockerfile` builds the migrations image: dbmate with `db/migrations/` built in. Build and tag it with the service
image, so each release's schema changes ship as a versioned artifact. To release:

1. Build the migrations image alongside the service image, with the same tag:
   ```bash
   docker build -t todo-migrations db
   ```
2. Run the migrations image against the database, before the new service version starts. Use a pre-deploy job, a Helm
   hook or an init container:
   ```bash
   docker run --rm -e DATABASE_URL="postgres://user:pass@host:5432/todo" todo-migrations
   ```
3. Start the new service version.

By default the image waits for the database, then runs `dbmate migrate --strict`: it applies pending migrations in order
and never creates the database. It skips the schema dump. The image is dbmate's static binary on
`distroless/static:nonroot`, so it runs as a non-root user and has no shell, package manager or database clients.

The image expects the database and the `todo` role the service connects as to exist already (`db/dev/init-db.sh` creates
both for compose). The user in `DATABASE_URL` must be able to create the `uuid-ossp` extension and grant
`pg_read_all_data` and `pg_write_all_data` to `todo`, as the first migrations do; on a managed Postgres, that's usually
its admin user.

Compose and CI's schema check use the Dockerfile's `dev` target instead: the upstream dbmate image, whose `pg_dump`
writes `db/schema.sql` back after migrating, with the working tree's `db/` mounted. The shipped image copies its dbmate
from that stage, so the `dev` stage's `FROM` line is the only place the dbmate image version is pinned. The integration
tests apply the same migrations with the dbmate Go library, versioned in `go.mod`.

## Shutdown

- **What happens.** On `SIGTERM` the service stops taking new requests. In-flight requests and running jobs get
  `SERVER_SHUTDOWN_TIMEOUT` (15 seconds) to finish. A job still running then is stopped, and another replica runs it
  again once its lease passes; it isn't counted as a failed run. Closing the connections afterwards takes at most 10
  seconds more.
- **A delay before stopping.** On Kubernetes, a pod is removed from the load balancer at about the same time it gets
  `SIGTERM`, so a few requests can still arrive after shutdown starts. Add a short delay before the signal, with
  Kubernetes's built-in `sleep` action (the image has no shell, so an `exec` of `sleep` won't work):
  ```yaml
  lifecycle:
    preStop:
      sleep:
        seconds: 5
  ```
- **Grace period.** Kubernetes kills the pod after `terminationGracePeriodSeconds` (default 30). Keep it longer than the
  `preStop` delay plus the shutdown time. With the defaults that's 5 + 15 + 10 seconds, exactly 30, with nothing to
  spare: set it to 40.

## Health probes

- **Which endpoint.** On Kubernetes, point the `livenessProbe` at `/health/live`, and the `readinessProbe` (and a
  `startupProbe`, if you use one) at `/health/ready`.
- **Why.** Liveness checks only the process. A Postgres, Redis or OpenFGA outage then takes replicas out of the load
  balancer instead of restarting them, which wouldn't bring the dependency back.
- **Not public.** Probes reach the pod directly, so keep `/health/live` and `/health/ready` off the public ingress, like
  [`/metrics`](#metrics). A failing check's entry in `/health/ready`'s body includes its error, which names hosts and
  the database user.
- **Bounded waits.** Each statement is bounded by `DATABASE_STATEMENTTIMEOUT`
  ([Configuration](../README.md#configuration)), so a stalled one fails and gives its connection back. A wait for a pool
  connection ends with the request: when the client goes away, or a job run's timeout passes.
- **Other dependencies.** A session lookup or write gives up after 3 seconds in all, reconnecting within that time if
  the Valkey connection dropped. A call to OpenFGA or Discord waits at most 10 seconds, and connecting to either at most
  5. OpenFGA calls aren't retried: a failed call fails the request, and a job retries through the queue.
- **Long statements.** A statement that's long by design, such as a backfill run as a job, raises its own limit inside
  its transaction (`SET LOCAL statement_timeout = '10min'`) instead of loosening the default for every request.

What the endpoints check is in [Observability](observability.md#health).

## Metrics

`/metrics` is served on the API's port, without authentication. Don't route it through the public ingress: let
Prometheus scrape the pod directly. Then only what runs inside the cluster can read the service's metrics.
