package todolist

import (
	"context"

	"github.com/google/uuid"

	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
)

// Repository runs todo_list queries. Every method takes the db.DBTX to run on (the pool, or a
// transaction), so the service decides the transaction boundary.
type Repository struct{}

// NewRepository returns a Repository.
func NewRepository() *Repository { return &Repository{} }

// ListByIDs returns one page of the given lists, oldest first. Run it in a REPEATABLE READ transaction
// (database.InReadSnapshot) so the count and the page come from one snapshot.
func (r *Repository) ListByIDs(
	ctx context.Context, q db.DBTX, ids []uuid.UUID, pageSize, page int,
) (domain.Page[TodoList], error) {
	if len(ids) == 0 {
		return repository.EmptyPage[TodoList](pageSize, page), nil
	}
	queries := db.New(q)
	total, err := queries.CountTodoListsByIDs(ctx, ids)
	if err != nil {
		return domain.Page[TodoList]{}, repository.Wrap(err)
	}
	rows, err := queries.ListTodoListsByIDs(ctx, db.ListTodoListsByIDsParams{
		Ids:       ids,
		RowLimit:  int32(pageSize),                          //nolint:gosec // bounded by api.MaxPageSize
		RowOffset: int32(repository.Offset(page, pageSize)), //nolint:gosec // bounded by the row count
	})
	if err != nil {
		return domain.Page[TodoList]{}, repository.Wrap(err)
	}
	data := make([]TodoList, len(rows))
	for i, row := range rows {
		data[i] = toDomain(row)
	}
	return repository.NewPage(data, int(total), pageSize, page), nil
}

// Get returns a list, or repository.ErrNotFound. With forUpdate it locks the row (waiting at most
// repository.DefaultLockTimeout), which requires q to be a transaction.
func (r *Repository) Get(ctx context.Context, q db.DBTX, id uuid.UUID, forUpdate bool) (TodoList, error) {
	queries := db.New(q)
	if !forUpdate {
		row, err := queries.GetTodoList(ctx, id)
		return toDomain(row), repository.Wrap(err)
	}
	if err := repository.SetLocalLockTimeout(ctx, q, repository.DefaultLockTimeout); err != nil {
		return TodoList{}, err
	}
	row, err := queries.GetTodoListForUpdate(ctx, id)
	return toDomain(row), repository.Wrap(err)
}

// Upsert inserts or updates a list and returns the stored row.
func (r *Repository) Upsert(ctx context.Context, q db.DBTX, l forSave) (TodoList, error) {
	row, err := db.New(q).UpsertTodoList(ctx, db.UpsertTodoListParams{
		ID:              l.ID,
		Name:            l.Name,
		Description:     l.Description,
		CreatedByUserID: l.CreatedByUserID,
	})
	return toDomain(row), repository.Wrap(err)
}

// Delete deletes a list, cascading to its todos. Returns repository.ErrNotFound if nothing was deleted.
func (r *Repository) Delete(ctx context.Context, q db.DBTX, id uuid.UUID) error {
	return repository.ExpectOne(db.New(q).DeleteTodoList(ctx, id))
}

func toDomain(row db.TodoList) TodoList {
	return TodoList{
		ID:              row.ID,
		Name:            row.Name,
		Description:     row.Description,
		CreatedByUserID: row.CreatedByUserID,
		CreatedAt:       row.CreatedAt.UTC(),
		UpdatedAt:       row.UpdatedAt.UTC(),
	}
}
