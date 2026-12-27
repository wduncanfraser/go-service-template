package todolist

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/platform/database"
	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
)

// Service owns todo-list business logic and authorization.
//
// Every method fails with an Error, converted where the failure arises (fromCheck, fromRepository, fromIdempotency,
// unexpected).
//
// Authorization checks run before the transaction opens, so a pooled database connection is never
// held across an OpenFGA round trip. Tuple writes run inside the transaction, so a failed tuple write
// rolls the row change back: a list is never committed without its owner tuple. A delete enqueues a
// job in the same transaction that removes the list's tuples after the commit.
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
func (s *Service) List(ctx context.Context, userID string, pageSize int, page int64) (domain.Page[TodoList], Error) {
	ids, err := s.authz.ListResourceIDs(ctx, userID, authorization.CanRead, authorization.TypeTodoList)
	if err != nil {
		return domain.Page[TodoList]{}, unexpected(err)
	}
	return database.InReadSnapshot(ctx, s.db, func(tx pgx.Tx) (domain.Page[TodoList], Error) {
		listed, err := s.repo.ListByIDs(ctx, tx, ids, pageSize, page)
		return listed, unexpected(err)
	}, unexpected)
}

// Get returns a list the user can read.
func (s *Service) Get(ctx context.Context, userID string, id uuid.UUID) (TodoList, Error) {
	notFound := &NotFoundError{ID: id}
	if err := s.authz.Check(ctx, userID, authorization.CanRead, authorization.TodoList{ID: id}); err != nil {
		return TodoList{}, fromCheck(err, notFound)
	}
	list, err := s.repo.Get(ctx, s.db, id)
	return list, fromRepository(err, notFound)
}

// Create creates a list owned by the user.
//
// With an idempotency Request, a retry with its key replays the first response instead of creating
// again (idempotency.Run); the key is stored in the same transaction.
func (s *Service) Create(
	ctx context.Context, userID string, in ForCreate, idem *idempotency.Request[TodoList],
) (idempotency.Outcome[TodoList], Error) {
	if err := in.Validate(); err != nil {
		return idempotency.Outcome[TodoList]{}, err
	}
	return database.InTx(ctx, s.db, func(tx pgx.Tx) (idempotency.Outcome[TodoList], Error) {
		return idempotency.Run(ctx, s.idem, tx, idem, func() (TodoList, Error) {
			saved, err := s.repo.Insert(ctx, tx, in.toSave(userID))
			if err != nil {
				return TodoList{}, unexpected(err)
			}
			owner := authorization.UserRelation{
				UserID: userID, Relation: authorization.RelationOwner, Resource: authorization.TodoList{ID: saved.ID},
			}
			return saved, unexpected(s.authz.WriteTuples(ctx, owner))
		}, fromIdempotency)
	}, unexpected)
}

// Update renames a list or changes its description. Requires can_write.
//
// It reads the list under lock, applies the update in the domain, and writes it guarded by the version read. With a
// precondition (the request's If-Match), the version read must meet it, or nothing is written and it's a
// *PreconditionFailedError.
func (s *Service) Update(
	ctx context.Context, userID string, in ForUpdate, precondition *domain.VersionPrecondition,
) (TodoList, Error) {
	if err := in.Validate(); err != nil {
		return TodoList{}, err
	}
	notFound := &NotFoundError{ID: in.ID}
	if err := s.authz.Check(ctx, userID, authorization.CanWrite, authorization.TodoList{ID: in.ID}); err != nil {
		return TodoList{}, fromCheck(err, notFound)
	}
	return database.InTx(ctx, s.db, func(tx pgx.Tx) (TodoList, Error) {
		current, err := s.repo.GetForUpdate(ctx, tx, in.ID)
		if err != nil {
			return TodoList{}, fromRepository(err, notFound)
		}
		if err := precondition.Check(current.Version); err != nil {
			return TodoList{}, &PreconditionFailedError{}
		}
		updated, err := s.repo.Update(ctx, tx, current.toSave().apply(in), current.Version)
		return updated, unexpected(err)
	}, unexpected)
}

// Delete deletes a list and its todos (by cascade), and enqueues a job in the same transaction that deletes every
// tuple involving it after commit: its owner/editor/viewer relations and its todos' parent_list links.
// Requires can_delete.
//
// With a precondition (the request's If-Match), the list is read under lock first and its version must meet it, or
// nothing is deleted and it's a *PreconditionFailedError.
func (s *Service) Delete(
	ctx context.Context, userID string, id uuid.UUID, precondition *domain.VersionPrecondition,
) Error {
	notFound := &NotFoundError{ID: id}
	resource := authorization.TodoList{ID: id}
	if err := s.authz.Check(ctx, userID, authorization.CanDelete, resource); err != nil {
		return fromCheck(err, notFound)
	}
	_, err := database.InTx(ctx, s.db, func(tx pgx.Tx) (struct{}, Error) {
		var version *int64
		if precondition != nil {
			current, err := s.repo.GetForUpdate(ctx, tx, id)
			if err != nil {
				return struct{}{}, fromRepository(err, notFound)
			}
			if err := precondition.Check(current.Version); err != nil {
				return struct{}{}, &PreconditionFailedError{}
			}
			version = &current.Version
		}
		if err := s.repo.Delete(ctx, tx, id, version); err != nil {
			return struct{}{}, fromRepository(err, notFound)
		}
		payload := authorization.DeleteTuplesPayload(resource)
		return struct{}{}, unexpected(jobs.Enqueue(ctx, tx, authorization.DeleteTuplesKind, payload))
	}, unexpected)
	return err
}
