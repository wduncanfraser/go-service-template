# Database

Migrations, the schema dump, and the sqlc code generated from the queries.

Add a migration (`dbmate new <name>`), or edit `db/queries/*.sql`, then run `make generate-db`. Applying migrations with
dbmate also re-dumps `db/schema.sql`. Commit that too.

sqlc reads the schema from `db/migrations` and the queries from `db/queries/*.sql`, so generation needs no live
database; the generated code is in `internal/gen/db/` and is never edited. How static and dynamic queries are split is
in [Architecture](architecture.md#sql-sqlc-plus-squirrel).

Migrations ship to an environment as a versioned image, run before the new service version starts; see
[Deployment](deployment.md#migrations-image).
