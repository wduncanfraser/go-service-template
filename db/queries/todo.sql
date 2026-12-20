-- Static todo queries. The paged/filtered todo list queries are dynamic (squirrel) and live in
-- internal/todo/repository.go instead; see the README's "Static vs dynamic queries" section.
--
-- Every single-todo query matches on id AND todo_list_id. That compound match is a security
-- invariant, not a convenience filter: authorization resolves a todo's permissions through its real
-- parent list regardless of the list id in the URL, so this is what rejects acting on a permitted
-- todo through the wrong list. Do not drop it.

-- name: GetTodo :one
SELECT * FROM todo WHERE id = @id AND todo_list_id = @todo_list_id;

-- name: GetTodoForUpdate :one
SELECT * FROM todo WHERE id = @id AND todo_list_id = @todo_list_id FOR UPDATE;

-- name: UpsertTodo :one
INSERT INTO todo (id, name, completed_at, todo_list_id, created_by_user_id)
VALUES (@id, @name, @completed_at, @todo_list_id, @created_by_user_id)
ON CONFLICT (id) DO UPDATE SET
    name = excluded.name,
    completed_at = excluded.completed_at
RETURNING *;

-- name: DeleteTodo :execrows
DELETE FROM todo WHERE id = @id AND todo_list_id = @todo_list_id;
