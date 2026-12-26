package todo

import (
	"context"
	"fmt"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
)

// psql builds Postgres ($1, $2, ...) placeholders.
var psql = sq.StatementBuilder.PlaceholderFormat(sq.Dollar)

// todoColumns are the columns of db.Todo. Dynamic queries select exactly these and scan into the
// sqlc-generated row struct by db tag, so they share its type and the toDomain mapper.
var todoColumns = []string{
	"id", "name", "completed_at", "created_at", "updated_at", "created_by_user_id", "todo_list_id", "version",
}

// Repository runs todo queries. Every method takes the db.DBTX to run on (the pool, or a
// transaction), so the service decides the transaction boundary.
//
// Single-row reads and writes are static sqlc queries (db/queries/todo.sql). The paged, filtered
// listings are dynamic: their WHERE clause depends on the request, so they are built with squirrel.
// That is the template's pattern for list and search endpoints; see docs/architecture.md.
type Repository struct{}

// NewRepository returns a Repository.
func NewRepository() *Repository { return &Repository{} }

// ListByListID returns one page of a list's todos. Run it in a REPEATABLE READ transaction
// (database.InReadSnapshot) so the count and the page come from one snapshot.
func (r *Repository) ListByListID(
	ctx context.Context, q db.DBTX, listID uuid.UUID, filter Filter, pageSize int, page int64,
) (domain.Page[Todo], error) {
	return r.listPaged(ctx, q, sq.And{sq.Eq{"todo_list_id": listID}, filter.condition()}, pageSize, page)
}

// ListByListIDs returns one page of the todos across the given lists. Run it in a REPEATABLE READ
// transaction (database.InReadSnapshot) so the count and the page come from one snapshot.
func (r *Repository) ListByListIDs(
	ctx context.Context, q db.DBTX, listIDs []uuid.UUID, filter Filter, pageSize int, page int64,
) (domain.Page[Todo], error) {
	if len(listIDs) == 0 {
		return repository.EmptyPage[Todo](pageSize, page), nil
	}
	return r.listPaged(ctx, q, sq.And{sq.Expr("todo_list_id = ANY(?)", listIDs), filter.condition()}, pageSize, page)
}

// condition is the filter as a WHERE fragment. An empty sq.And renders as "(1=1)".
func (f Filter) condition() sq.Sqlizer {
	switch {
	case f.Completed == nil:
		return sq.And{}
	case *f.Completed:
		return sq.NotEq{"completed_at": nil} // IS NOT NULL
	default:
		return sq.Eq{"completed_at": nil} // IS NULL
	}
}

// listPaged runs the count and page queries with one shared condition, so the total can't drift
// from the rows returned.
func (r *Repository) listPaged(
	ctx context.Context, q db.DBTX, where sq.Sqlizer, pageSize int, page int64,
) (domain.Page[Todo], error) {
	countSQL, countArgs, err := psql.Select("count(*)").From("todo").Where(where).ToSql()
	if err != nil {
		return domain.Page[Todo]{}, fmt.Errorf("build count query: %w", err)
	}
	var total int64
	if err := q.QueryRow(ctx, countSQL, countArgs...).Scan(&total); err != nil {
		return domain.Page[Todo]{}, repository.Wrap(err)
	}
	if repository.PastLastPage(page, total, pageSize) {
		return repository.NewPage([]Todo{}, total, pageSize, page), nil
	}

	pageSQL, pageArgs, err := psql.Select(todoColumns...).From("todo").Where(where).
		OrderBy("created_at ASC", "id ASC").
		Limit(uint64(pageSize)).                           //nolint:gosec // bounded by api.MaxPageSize
		Offset(uint64(repository.Offset(page, pageSize))). //nolint:gosec // an existing page: 0 <= offset < total
		ToSql()
	if err != nil {
		return domain.Page[Todo]{}, fmt.Errorf("build page query: %w", err)
	}
	rows, err := q.Query(ctx, pageSQL, pageArgs...)
	if err != nil {
		return domain.Page[Todo]{}, repository.Wrap(err)
	}
	dbRows, err := pgx.CollectRows(rows, pgx.RowToStructByName[db.Todo])
	if err != nil {
		return domain.Page[Todo]{}, repository.Wrap(err)
	}
	data := make([]Todo, len(dbRows))
	for i, row := range dbRows {
		data[i] = toDomain(row)
	}
	return repository.NewPage(data, total, pageSize, page), nil
}

// Get returns a todo in a list, or repository.ErrNotFound.
//
// The id + todo_list_id match is a security invariant; see db/queries/todo.sql.
func (r *Repository) Get(ctx context.Context, q db.DBTX, listID, id uuid.UUID) (Todo, error) {
	row, err := db.New(q).GetTodo(ctx, db.GetTodoParams{ID: id, TodoListID: listID})
	return toDomain(row), repository.Wrap(err)
}

// GetForUpdate returns a todo in a list and locks its row until tx ends (waiting at most
// repository.DefaultLockTimeout), or repository.ErrNotFound. It matches like Get.
func (r *Repository) GetForUpdate(ctx context.Context, tx pgx.Tx, listID, id uuid.UUID) (Todo, error) {
	if err := repository.SetLocalLockTimeout(ctx, tx, repository.DefaultLockTimeout); err != nil {
		return Todo{}, err
	}
	row, err := db.New(tx).GetTodoForUpdate(ctx, db.GetTodoForUpdateParams{ID: id, TodoListID: listID})
	return toDomain(row), repository.Wrap(err)
}

// Insert creates a todo at version 1 and returns the stored row. An existing id is a constraint violation, never an
// overwrite.
func (r *Repository) Insert(ctx context.Context, q db.DBTX, t forSave) (Todo, error) {
	row, err := db.New(q).InsertTodo(ctx, db.InsertTodoParams{
		ID:              t.ID,
		Name:            t.Name,
		CompletedAt:     t.CompletedAt,
		TodoListID:      t.TodoListID,
		CreatedByUserID: t.CreatedByUserID,
	})
	return toDomain(row), repository.Wrap(err)
}

// Update persists what the domain saves (every field of forSave, as Insert does; which may change is the domain's rule)
// and increments the version. The write is guarded by version, the version the caller read under lock, so it can't
// overwrite a change it didn't see. Returns repository.ErrNotFound if the todo is gone or its version is no longer
// version.
func (r *Repository) Update(ctx context.Context, q db.DBTX, t forSave, version int64) (Todo, error) {
	row, err := db.New(q).UpdateTodo(ctx, db.UpdateTodoParams{
		ID:              t.ID,
		Name:            t.Name,
		CompletedAt:     t.CompletedAt,
		TodoListID:      t.TodoListID,
		CreatedByUserID: t.CreatedByUserID,
		Version:         version,
	})
	return toDomain(row), repository.Wrap(err)
}

// Delete deletes a todo. With a version, it deletes only if the todo is still at that version. Returns
// repository.ErrNotFound if nothing was deleted.
func (r *Repository) Delete(ctx context.Context, q db.DBTX, listID, id uuid.UUID, version *int64) error {
	queries := db.New(q)
	if version == nil {
		return repository.ExpectOne(queries.DeleteTodo(ctx, db.DeleteTodoParams{ID: id, TodoListID: listID}))
	}
	return repository.ExpectOne(queries.DeleteTodoAtVersion(
		ctx, db.DeleteTodoAtVersionParams{ID: id, TodoListID: listID, Version: *version},
	))
}

func toDomain(row db.Todo) Todo {
	t := Todo{
		ID:              row.ID,
		Name:            row.Name,
		TodoListID:      row.TodoListID,
		CreatedByUserID: row.CreatedByUserID,
		CreatedAt:       row.CreatedAt.UTC(),
		UpdatedAt:       row.UpdatedAt.UTC(),
		Version:         row.Version,
	}
	if row.CompletedAt != nil {
		completed := row.CompletedAt.UTC()
		t.CompletedAt = &completed
	}
	return t
}
