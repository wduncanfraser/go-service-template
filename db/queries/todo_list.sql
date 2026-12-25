-- Static todo_list queries. sqlc type-checks these against db/migrations at generate time.

-- name: CountTodoListsByIDs :one
SELECT count(*) FROM todo_list WHERE id = ANY(@ids::uuid[]);

-- name: ListTodoListsByIDs :many
SELECT * FROM todo_list
WHERE id = ANY(@ids::uuid[])
ORDER BY created_at ASC, id ASC
LIMIT @row_limit OFFSET sqlc.arg(row_offset)::bigint;

-- name: GetTodoList :one
SELECT * FROM todo_list WHERE id = @id;

-- name: GetTodoListForUpdate :one
SELECT * FROM todo_list WHERE id = @id FOR NO KEY UPDATE;

-- InsertTodoList creates a list at version 1. An existing id is a constraint violation, never an overwrite.
-- name: InsertTodoList :one
INSERT INTO todo_list (id, name, description, created_by_user_id)
VALUES (@id, @name, @description, @created_by_user_id)
RETURNING *;

-- UpdateTodoList persists what the domain saves (every column InsertTodoList writes; which may change is the domain's
-- rule) and increments the version, guarded by the version the caller read under lock. No row means the list is gone
-- or was changed since.
-- name: UpdateTodoList :one
UPDATE todo_list
SET name = @name, description = @description, created_by_user_id = @created_by_user_id, version = version + 1
WHERE id = @id AND version = @version
RETURNING *;

-- name: DeleteTodoList :execrows
DELETE FROM todo_list WHERE id = @id;

-- name: DeleteTodoListAtVersion :execrows
DELETE FROM todo_list WHERE id = @id AND version = @version;
