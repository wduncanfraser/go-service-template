package todolist

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
)

// Repository runs todo_list queries. Every method takes the db.DBTX to run on (the pool, or a
// transaction), so the service decides the transaction boundary.
type Repository struct{}

// NewRepository returns a Repository.
func NewRepository() *Repository { return &Repository{} }

// ListByIDs returns one page of the given lists, oldest first, then by id. Run it in a REPEATABLE READ
// transaction (database.InReadSnapshot) so the count and the page come from one snapshot.
func (r *Repository) ListByIDs(
	ctx context.Context, q db.DBTX, ids []uuid.UUID, pageSize int, page int64,
) (domain.Page[TodoList], error) {
	if len(ids) == 0 {
		return repository.EmptyPage[TodoList](pageSize, page), nil
	}
	queries := db.New(q)
	total, err := queries.CountTodoListsByIDs(ctx, ids)
	if err != nil {
		return domain.Page[TodoList]{}, repository.Wrap(err)
	}
	if repository.PastLastPage(page, total, pageSize) {
		return repository.NewPage([]TodoList{}, total, pageSize, page), nil
	}
	rows, err := queries.ListTodoListsByIDs(ctx, db.ListTodoListsByIDsParams{
		Ids:       ids,
		RowLimit:  int32(pageSize), //nolint:gosec // bounded by api.MaxPageSize
		RowOffset: repository.Offset(page, pageSize),
	})
	if err != nil {
		return domain.Page[TodoList]{}, repository.Wrap(err)
	}
	data := make([]TodoList, len(rows))
	for i, row := range rows {
		data[i] = toDomain(row)
	}
	return repository.NewPage(data, total, pageSize, page), nil
}

// Get returns a list, or repository.ErrNotFound.
func (r *Repository) Get(ctx context.Context, q db.DBTX, id uuid.UUID) (TodoList, error) {
	row, err := db.New(q).GetTodoList(ctx, id)
	return toDomain(row), repository.Wrap(err)
}

// GetForUpdate returns a list and locks its row until tx ends (waiting at most repository.DefaultLockTimeout), or
// repository.ErrNotFound.
func (r *Repository) GetForUpdate(ctx context.Context, tx pgx.Tx, id uuid.UUID) (TodoList, error) {
	if err := repository.SetLocalLockTimeout(ctx, tx, repository.DefaultLockTimeout); err != nil {
		return TodoList{}, err
	}
	row, err := db.New(tx).GetTodoListForUpdate(ctx, id)
	return toDomain(row), repository.Wrap(err)
}

// Insert creates a list at version 1 and returns the stored row. An existing id is a constraint violation, never an
// overwrite.
func (r *Repository) Insert(ctx context.Context, q db.DBTX, l forSave) (TodoList, error) {
	row, err := db.New(q).InsertTodoList(ctx, db.InsertTodoListParams{
		ID:              l.ID,
		Name:            l.Name,
		Description:     l.Description,
		CreatedByUserID: l.CreatedByUserID,
	})
	return toDomain(row), repository.Wrap(err)
}

// Update persists what the domain saves (every field of forSave, as Insert does; which may change is the domain's rule)
// and increments the version. The write is guarded by version, the version the caller read under lock, so it can't
// overwrite a change it didn't see. Returns repository.ErrNotFound if the list is gone or its version is no longer
// version.
func (r *Repository) Update(ctx context.Context, q db.DBTX, l forSave, version int64) (TodoList, error) {
	row, err := db.New(q).UpdateTodoList(ctx, db.UpdateTodoListParams{
		ID:              l.ID,
		Name:            l.Name,
		Description:     l.Description,
		CreatedByUserID: l.CreatedByUserID,
		Version:         version,
	})
	return toDomain(row), repository.Wrap(err)
}

// Delete deletes a list, cascading to its todos. With a version, it deletes only if the list is still at that
// version. Returns repository.ErrNotFound if nothing was deleted.
func (r *Repository) Delete(ctx context.Context, q db.DBTX, id uuid.UUID, version *int64) error {
	queries := db.New(q)
	if version == nil {
		return repository.ExpectOne(queries.DeleteTodoList(ctx, id))
	}
	return repository.ExpectOne(queries.DeleteTodoListAtVersion(
		ctx, db.DeleteTodoListAtVersionParams{ID: id, Version: *version},
	))
}

func toDomain(row db.TodoList) TodoList {
	return TodoList{
		ID:              row.ID,
		Name:            row.Name,
		Description:     row.Description,
		CreatedByUserID: row.CreatedByUserID,
		CreatedAt:       row.CreatedAt.UTC(),
		UpdatedAt:       row.UpdatedAt.UTC(),
		Version:         row.Version,
	}
}
