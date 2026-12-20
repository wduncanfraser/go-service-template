-- Static todo_list queries. sqlc type-checks these against db/migrations at generate time.

-- name: CountTodoListsByIDs :one
SELECT count(*) FROM todo_list WHERE id = ANY(@ids::uuid[]);

-- name: ListTodoListsByIDs :many
SELECT * FROM todo_list
WHERE id = ANY(@ids::uuid[])
ORDER BY created_at ASC
LIMIT @row_limit OFFSET @row_offset;

-- name: GetTodoList :one
SELECT * FROM todo_list WHERE id = @id;

-- name: GetTodoListForUpdate :one
SELECT * FROM todo_list WHERE id = @id FOR UPDATE;

-- name: UpsertTodoList :one
INSERT INTO todo_list (id, name, description, created_by_user_id)
VALUES (@id, @name, @description, @created_by_user_id)
ON CONFLICT (id) DO UPDATE SET
    name = excluded.name,
    description = excluded.description
RETURNING *;

-- name: DeleteTodoList :execrows
DELETE FROM todo_list WHERE id = @id;
