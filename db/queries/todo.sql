-- Static todo queries. The paged/filtered todo list queries are dynamic (squirrel) and live in
-- internal/todo/repository.go instead; see "SQL: sqlc plus squirrel" in docs/architecture.md.
--
-- Every single-todo query matches on id AND todo_list_id. That compound match is a security
-- invariant, not a convenience filter: authorization resolves a todo's permissions through its real
-- parent list regardless of the list id in the URL, so this is what rejects acting on a permitted
-- todo through the wrong list. Do not drop it.

-- name: GetTodo :one
SELECT * FROM todo WHERE id = @id AND todo_list_id = @todo_list_id;

-- name: GetTodoForUpdate :one
SELECT * FROM todo WHERE id = @id AND todo_list_id = @todo_list_id FOR NO KEY UPDATE;

-- InsertTodo creates a todo at version 1. An existing id is a constraint violation, never an overwrite.
-- name: InsertTodo :one
INSERT INTO todo (id, name, completed_at, todo_list_id, created_by_user_id)
VALUES (@id, @name, @completed_at, @todo_list_id, @created_by_user_id)
RETURNING *;

-- UpdateTodo persists what the domain saves (every column InsertTodo writes; which may change is the domain's rule) and
-- increments the version, guarded by the version the caller read under lock. No row means the todo is gone or was
-- changed since.
-- name: UpdateTodo :one
UPDATE todo
SET name = @name, completed_at = @completed_at, todo_list_id = @todo_list_id, created_by_user_id = @created_by_user_id,
    version = version + 1
WHERE id = @id AND todo_list_id = @todo_list_id AND version = @version
RETURNING *;

-- name: DeleteTodo :execrows
DELETE FROM todo WHERE id = @id AND todo_list_id = @todo_list_id;

-- name: DeleteTodoAtVersion :execrows
DELETE FROM todo WHERE id = @id AND todo_list_id = @todo_list_id AND version = @version;
