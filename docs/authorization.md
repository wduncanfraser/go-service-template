# Authorization

Access control is relationship-based (ReBAC) via [OpenFGA](https://openfga.dev), not ownership columns in the
database. The model is defined in [`fga/authorization-model.fga`](../fga/authorization-model.fga); that file is the
source of truth.

- **Relations.** Users get `owner`, `editor` or `viewer` on a `todo_list`. These compute `can_read`, `can_write` and
  `can_delete`, which todos inherit through their `parent_list` link. A todo has no relations of its own, so it
  can't be shared separately from its list. Per-todo sharing would be mostly a model change: add relations to
  `type todo` and union them with the inherited ones. The service code already checks the specific resource and
  writes tuples generically. One gap remains: deleting a list removes its todos through the database cascade, and
  tuple cleanup runs for the list only, so the todos' own relations would be left behind.
- **404 versus 403.** `Check` returns `authorization.ErrNotFound` (→ 404) when the user has no access at all, so the
  resource's existence isn't revealed. It returns `*ForbiddenError` (→ 403) when they can read the resource but lack
  the attempted permission.
- **Transactions.** Checks run *before* the transaction opens, so a slow OpenFGA call never holds a pool connection.
  Tuple writes and deletes run *inside* it, so a failed OpenFGA write rolls back the DB change, and a resource is
  never committed without its owner tuple.
- **Consistency.** Checks use OpenFGA's default (strong) consistency, so a permission change applies on the next
  request. If you enable OpenFGA's check cache or read replicas, pass a stronger
  [`consistency`](https://openfga.dev/docs/interacting/consistency) preference where read-your-writes matters.
- **Deleting a resource.** OpenFGA has no cascade or delete-by-pattern, so `DeleteAllTuplesFor` enumerates every
  tuple that involves the resource and deletes them.
  - Deletes are chunked, at most 100 per request. The SDK doesn't return errors for non-transactional chunks, so the
    implementation checks each tuple's status itself.
  - The links pointing at the resource (a list's todos' `parent_list`) are deleted first and the resource's own
    relations last. Which links point at a type comes from the authorization model (every relation that may directly
    relate it, wildcards aside), so a relation added to `fga/authorization-model.fga` is cleaned up without code
    changes.
  - Two limits: tuples written through a relation a newer model removed aren't found, and only one level is cleaned,
    so resources the database cascade removes with this one (a list's todos) keep their own tuples apart from their
    links to it. Today a todo has none.
  - Postgres and OpenFGA aren't one transaction, so the cleanup doesn't run in the request. The delete commits the row
    removal together with a [background job](background-jobs.md) (`authorization.delete_tuples`), which runs
    `DeleteAllTuplesFor` after commit and retries it until it succeeds (it's idempotent). Until then the leftover tuples
    are harmless: listings only return resources whose rows exist, and a check on a deleted resource is a 404.
- **Listing.** `GET /todo-lists` and `GET /todos` return everything the caller can read, including lists shared with
  them, through `ListResourceIDs` (OpenFGA ListObjects). This is simple, but it caps out around 1000 objects. At
  scale, keep a denormalized access index, such as a join table fed by OpenFGA's `/changes` feed, and join it into
  the normal query.
- **Store.** The store is resolved by `OPENFGA_STORENAME` for local convenience. Store names aren't unique, so set
  `OPENFGA_STOREID` in any shared environment.
- **Provisioning.** The store and model are created by the `fga-provision` service in compose, and by the
  integration-test setup. In compose, OpenFGA persists to its own `openfga` database on the shared Postgres
  (created by `db/dev/init-db.sh`), and provisioning is idempotent, so repeated `up` never creates duplicate stores.

Under load, OpenFGA is the first bottleneck; see [Testing](testing.md#load-testing).
