# Database

The schema is managed with migrations, and sqlc generates typed Go from the SQL queries.

## Migrations

Migrations are SQL files in `db/migrations/`, run by [dbmate](https://github.com/amacneil/dbmate). dbmate keeps a dump
of the schema in `db/schema.sql`; commit it with the migration.

To change the schema or a query:

1. Create a migration with `dbmate new <name>`, or edit a query in `db/queries/*.sql`.
2. Apply a migration with `dbmate up`. This also rewrites `db/schema.sql`.
3. Run `make generate-db`. sqlc reads the schema from `db/migrations` and the queries from `db/queries/*.sql`, so it
   needs no live database. The generated code is in `internal/gen/db/`; never edit it. CI fails if it drifts.

How static and dynamic queries are split is in [Architecture](architecture.md#sql-sqlc-plus-squirrel).

In an environment, migrations run from a versioned image before the new service version starts; see
[Deployment](deployment.md#migrations-image).
