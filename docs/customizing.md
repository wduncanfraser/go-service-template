# Customizing

How to make the template your own service: renaming it, replacing the example todo API, and adding a feature module.

## Renaming

The template's names appear in a few groups. Change each group together.

- **The module path**, `github.com/wduncanfraser/go-service-template`: `go.mod`, every import, and `.golangci.yml`,
  which names it in three places (wrapcheck's `ignore-package-globs`, depguard's rules and goimports' `local-prefixes`).
  If `.golangci.yml` keeps the old path, the lint rules match nothing and `make lint` reports every internal error
  return as unwrapped. To change them all at once:
  ```bash
  old=github.com/wduncanfraser/go-service-template
  git grep -l "$old" | xargs sed -i "s#$old#<your module>#g"
  ```
- **The project name**, `go-service-template`: the default trace service name (`internal/platform/telemetry`) and the
  image tags in `delivery.yml`'s `docker-build` job. `git grep -n go-service-template` lists them, along with the module
  path.
- **The Problem type URLs**, `https://example.com/errors/...`: `internal/core/api/`, `docs/api.md`, the README, and the
  tests that check them. Point them at a page you host.
- **The database**, `todo`: the database and the role the service connects as. They're set together in
  `db/dev/init-db.sh` (compose), the role migration `db/migrations/20250719163501_role_setup.sql`, compose's
  `DATABASE_URL`, the defaults in `internal/config`, `delivery.yml`'s `db-codegen` job, and the integration tests'
  containers. Rename the role in a new migration, not by editing the old one, if any database already has it.
- **The OpenFGA store**, `todo`: `OPENFGA_STORENAME`. The service looks the store up by this name, and compose's
  `fga-provision` creates it under the same variable, so setting it in `.env` is enough.
- **The contract**, `contracts/todo/` and its bundle `api/openapi/todo.yaml`: `git grep -n todo.yaml` lists what names
  it (the Makefile, `api/embed.go`, the `api-breaking-changes` job). That job compares the bundle with `main`'s, so the
  PR that renames it fails the check once (see the next section).

## Replacing the example API

The todo lists and todos are an example. Replacing them removes their endpoints, which is a breaking change, so the PR
that does it fails the `api-breaking-changes` check, and with it `required-pr-checks`. That's expected for this one PR:
merge it with an administrator's override. From then on, the check compares changes with your own API.

Remove the example the same way you'd add a module (below), in reverse: its contract paths, its package, its wiring, its
OpenFGA types, its queries, and a migration that drops its tables.

## Adding a feature module

Follow `internal/todolist/` as the example. A module that owns a resource needs:

1. **The contract.** Add its paths under `contracts/todo/paths/`, reference them from `contracts/todo/openapi.yaml`,
   then run `make contracts-build` and `make generate-api`.
2. **The table and queries.** Add a migration and its queries in `db/queries/` ([Database](database.md)), then run
   `make generate-db`.
3. **Authorization.** Add the type to `fga/authorization-model.fga`, and to the resource types in
   `internal/core/authorization/types.go`. [Authorization](authorization.md) covers the model.
4. **The module.** A package under `internal/` with its domain, validation, repository, service and handler, as in
   `internal/todolist/`. Add it to depguard's deny list in `.golangci.yml`, so the core and platform packages can't
   import it.
5. **Wiring.** Build the service and handler in `internal/app/app.go`, and embed the handler in `apiServer`
   (`internal/app/router.go`); the compiler checks that the handlers cover every operation in the spec. A job handler
   the module owns goes in the worker's handler list in `app.go` ([Background jobs](background-jobs.md)).
6. **Tests.** The integration tests empty every table before each test, so a new table needs nothing there.
