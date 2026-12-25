package todolist

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/platform/database"
	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
)

// NotFoundError means the list doesn't exist or the user can't see it.
type NotFoundError struct{ ID uuid.UUID }

func (e *NotFoundError) Error() string { return fmt.Sprintf("todo list %s not found", e.ID) }

// Service owns todo-list business logic and authorization.
//
// Errors: *NotFoundError, *authorization.ForbiddenError, validation.Errors, or (wrapped) anything
// else, which callers treat as unexpected.
//
// Authorization checks run before the transaction opens, so a pooled database connection is never
// held across an OpenFGA round trip. Tuple writes and deletes run inside the transaction, so a failed
// tuple write rolls the row change back: a list is never committed without its owner tuple.
type Service struct {
	db    database.DB
	repo  *Repository
	authz authorization.Service
	idem  *idempotency.Keys
}

// NewService returns a Service.
func NewService(db database.DB, repo *Repository, authz authorization.Service, idem *idempotency.Keys) *Service {
	return &Service{db: db, repo: repo, authz: authz, idem: idem}
}

// List returns the page of lists the user can read, including lists shared with them. The
// read-snapshot transaction gives the count and page queries one consistent snapshot.
func (s *Service) List(ctx context.Context, userID string, pageSize int, page int64) (domain.Page[TodoList], error) {
	ids, err := s.authz.ListResourceIDs(ctx, userID, authorization.CanRead, authorization.TypeTodoList)
	if err != nil {
		return domain.Page[TodoList]{}, err
	}
	return database.InReadSnapshot(ctx, s.db, func(tx pgx.Tx) (domain.Page[TodoList], error) {
		return s.repo.ListByIDs(ctx, tx, ids, pageSize, page)
	})
}

// Get returns a list the user can read.
func (s *Service) Get(ctx context.Context, userID string, id uuid.UUID) (TodoList, error) {
	notFound := &NotFoundError{ID: id}
	if err := s.authz.Check(ctx, userID, authorization.CanRead, authorization.TodoList{ID: id}); err != nil {
		return TodoList{}, authorization.ReplaceNotFound(err, notFound)
	}
	list, err := s.repo.Get(ctx, s.db, id, false)
	return list, repository.ReplaceNotFound(err, notFound)
}

// Create creates a list owned by the user.
//
// With an idempotency Request, a retry with its key replays the first response instead of creating
// again (idempotency.Run); the key is stored in the same transaction.
func (s *Service) Create(
	ctx context.Context, userID string, in ForCreate, idem *idempotency.Request[TodoList],
) (idempotency.Outcome[TodoList], error) {
	if err := in.Validate(); err != nil {
		return idempotency.Outcome[TodoList]{}, err
	}
	return database.InTx(ctx, s.db, func(tx pgx.Tx) (idempotency.Outcome[TodoList], error) {
		return idempotency.Run(ctx, s.idem, tx, idem, func() (TodoList, error) {
			saved, err := s.repo.Insert(ctx, tx, in.toSave(userID))
			if err != nil {
				return TodoList{}, err
			}
			owner := authorization.UserRelation{
				UserID: userID, Relation: authorization.RelationOwner, Resource: authorization.TodoList{ID: saved.ID},
			}
			if err := s.authz.WriteTuples(ctx, owner); err != nil {
				return TodoList{}, err
			}
			return saved, nil
		})
	})
}

// Update renames a list or changes its description. Requires can_write.
//
// It reads the list under lock, applies the update in the domain, and writes it guarded by the version read. With a
// precondition (the request's If-Match), the version read must meet it, or nothing is written and it's
// domain.ErrPreconditionFailed.
func (s *Service) Update(
	ctx context.Context, userID string, in ForUpdate, precondition *domain.VersionPrecondition,
) (TodoList, error) {
	if err := in.Validate(); err != nil {
		return TodoList{}, err
	}
	notFound := &NotFoundError{ID: in.ID}
	if err := s.authz.Check(ctx, userID, authorization.CanWrite, authorization.TodoList{ID: in.ID}); err != nil {
		return TodoList{}, authorization.ReplaceNotFound(err, notFound)
	}
	return database.InTx(ctx, s.db, func(tx pgx.Tx) (TodoList, error) {
		current, err := s.repo.Get(ctx, tx, in.ID, true)
		if err != nil {
			return TodoList{}, repository.ReplaceNotFound(err, notFound)
		}
		if err := precondition.Check(current.Version); err != nil {
			return TodoList{}, err
		}
		return s.repo.Update(ctx, tx, current.toSave().apply(in), current.Version)
	})
}

// Delete deletes a list and its todos (by cascade), and enqueues a job in the same transaction that deletes every
// tuple involving it after commit: its owner/editor/viewer relations and its todos' parent_list links.
// Requires can_delete.
//
// With a precondition (the request's If-Match), the list is read under lock first and its version must meet it, or
// nothing is deleted and it's domain.ErrPreconditionFailed.
func (s *Service) Delete(
	ctx context.Context, userID string, id uuid.UUID, precondition *domain.VersionPrecondition,
) error {
	notFound := &NotFoundError{ID: id}
	resource := authorization.TodoList{ID: id}
	if err := s.authz.Check(ctx, userID, authorization.CanDelete, resource); err != nil {
		return authorization.ReplaceNotFound(err, notFound)
	}
	_, err := database.InTx(ctx, s.db, func(tx pgx.Tx) (struct{}, error) {
		var version *int64
		if precondition != nil {
			current, err := s.repo.Get(ctx, tx, id, true)
			if err != nil {
				return struct{}{}, repository.ReplaceNotFound(err, notFound)
			}
			if err := precondition.Check(current.Version); err != nil {
				return struct{}{}, err
			}
			version = &current.Version
		}
		if err := s.repo.Delete(ctx, tx, id, version); err != nil {
			return struct{}{}, repository.ReplaceNotFound(err, notFound)
		}
		return struct{}{}, jobs.Enqueue(ctx, tx, authorization.DeleteTuplesKind, authorization.DeleteTuplesPayload(resource))
	})
	return err
}
