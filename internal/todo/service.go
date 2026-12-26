package todo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/platform/database"
	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
)

// Service owns todo business logic and authorization. Operations on the collection (list, create)
// check the parent authorization.TodoList; operations on an existing todo check the specific
// authorization.Todo, which inherits from its list.
//
// Every method fails with an Error, converted where the failure arises (fromCheck, fromRepository, fromIdempotency,
// unexpected).
//
// As in todolist.Service, checks run before the transaction and tuple writes run inside it.
type Service struct {
	db    database.DB
	repo  *Repository
	authz authorization.Service
	idem  *idempotency.Keys
	now   func() time.Time
}

// NewService returns a Service.
func NewService(db database.DB, repo *Repository, authz authorization.Service, idem *idempotency.Keys) *Service {
	return &Service{db: db, repo: repo, authz: authz, idem: idem, now: time.Now}
}

// ListAll returns the page of todos across every list the user can read.
func (s *Service) ListAll(
	ctx context.Context, userID string, filter Filter, pageSize int, page int64,
) (domain.Page[Todo], Error) {
	listIDs, err := s.authz.ListResourceIDs(ctx, userID, authorization.CanRead, authorization.TypeTodoList)
	if err != nil {
		return domain.Page[Todo]{}, unexpected(err)
	}
	return database.InReadSnapshot(ctx, s.db, func(tx pgx.Tx) (domain.Page[Todo], Error) {
		listed, err := s.repo.ListByListIDs(ctx, tx, listIDs, filter, pageSize, page)
		return listed, unexpected(err)
	}, unexpected)
}

// ListByList returns the page of a list's todos.
func (s *Service) ListByList(
	ctx context.Context, userID string, listID uuid.UUID, filter Filter, pageSize int, page int64,
) (domain.Page[Todo], Error) {
	denied := s.authz.Check(ctx, userID, authorization.CanRead, authorization.TodoList{ID: listID})
	if denied != nil {
		return domain.Page[Todo]{}, fromCheck(denied, &ListNotFoundError{ID: listID})
	}
	return database.InReadSnapshot(ctx, s.db, func(tx pgx.Tx) (domain.Page[Todo], Error) {
		listed, err := s.repo.ListByListID(ctx, tx, listID, filter, pageSize, page)
		return listed, unexpected(err)
	}, unexpected)
}

// Get returns a todo the user can read.
func (s *Service) Get(ctx context.Context, userID string, listID, id uuid.UUID) (Todo, Error) {
	notFound := &NotFoundError{ID: id}
	denied := s.authz.Check(ctx, userID, authorization.CanRead, authorization.Todo{ID: id, ListID: listID})
	if denied != nil {
		return Todo{}, fromCheck(denied, notFound)
	}
	t, err := s.repo.Get(ctx, s.db, listID, id)
	return t, fromRepository(err, notFound)
}

// Create adds a todo to a list and writes its parent_list tuple in the same transaction, so a failed
// tuple write never leaves a committed todo nobody can reach. Requires can_write on the list.
//
// With an idempotency Request, a retry with its key replays the first response instead of creating
// again (idempotency.Run); the key is stored in the same transaction.
func (s *Service) Create(
	ctx context.Context, userID string, listID uuid.UUID, in ForCreate, idem *idempotency.Request[Todo],
) (idempotency.Outcome[Todo], Error) {
	if err := in.Validate(); err != nil {
		return idempotency.Outcome[Todo]{}, err
	}
	denied := s.authz.Check(ctx, userID, authorization.CanWrite, authorization.TodoList{ID: listID})
	if denied != nil {
		return idempotency.Outcome[Todo]{}, fromCheck(denied, &ListNotFoundError{ID: listID})
	}
	return database.InTx(ctx, s.db, func(tx pgx.Tx) (idempotency.Outcome[Todo], Error) {
		return idempotency.Run(ctx, s.idem, tx, idem, func() (Todo, Error) {
			saved, err := s.repo.Insert(ctx, tx, in.toSave(listID, userID))
			if errors.Is(err, repository.ErrConstraintViolation) {
				// A todo's only constraints are its generated id and its list's foreign key: the list was deleted
				// after the check, before its tuples were.
				return Todo{}, &ListNotFoundError{ID: listID}
			}
			if err != nil {
				return Todo{}, unexpected(err)
			}
			return saved, unexpected(s.authz.WriteTuples(ctx, parentLink(saved.ID, listID)))
		}, fromIdempotency)
	}, unexpected)
}

// Update renames a todo and sets its completion. Requires can_write.
//
// It reads the todo under lock, applies the update in the domain (which keeps an existing completion time), and
// writes it guarded by the version read. With a precondition (the request's If-Match), the version read must meet
// it, or nothing is written and it's a *PreconditionFailedError.
func (s *Service) Update(
	ctx context.Context, userID string, listID uuid.UUID, in ForUpdate, precondition *domain.VersionPrecondition,
) (Todo, Error) {
	if err := in.Validate(); err != nil {
		return Todo{}, err
	}
	notFound := &NotFoundError{ID: in.ID}
	denied := s.authz.Check(ctx, userID, authorization.CanWrite, authorization.Todo{ID: in.ID, ListID: listID})
	if denied != nil {
		return Todo{}, fromCheck(denied, notFound)
	}
	return database.InTx(ctx, s.db, func(tx pgx.Tx) (Todo, Error) {
		current, err := s.repo.GetForUpdate(ctx, tx, listID, in.ID)
		if err != nil {
			return Todo{}, fromRepository(err, notFound)
		}
		if err := precondition.Check(current.Version); err != nil {
			return Todo{}, &PreconditionFailedError{}
		}
		updated, err := s.repo.Update(ctx, tx, current.toSave().apply(in, s.now().UTC()), current.Version)
		return updated, unexpected(err)
	}, unexpected)
}

// Delete deletes a todo, and enqueues a job in the same transaction that deletes its tuples after commit.
// Requires can_delete.
//
// With a precondition (the request's If-Match), the todo is read under lock first and its version must meet it, or
// nothing is deleted and it's a *PreconditionFailedError.
func (s *Service) Delete(
	ctx context.Context, userID string, listID, id uuid.UUID, precondition *domain.VersionPrecondition,
) Error {
	notFound := &NotFoundError{ID: id}
	denied := s.authz.Check(ctx, userID, authorization.CanDelete, authorization.Todo{ID: id, ListID: listID})
	if denied != nil {
		return fromCheck(denied, notFound)
	}
	_, err := database.InTx(ctx, s.db, func(tx pgx.Tx) (struct{}, Error) {
		var version *int64
		if precondition != nil {
			current, err := s.repo.GetForUpdate(ctx, tx, listID, id)
			if err != nil {
				return struct{}{}, fromRepository(err, notFound)
			}
			if err := precondition.Check(current.Version); err != nil {
				return struct{}{}, &PreconditionFailedError{}
			}
			version = &current.Version
		}
		if err := s.repo.Delete(ctx, tx, listID, id, version); err != nil {
			return struct{}{}, fromRepository(err, notFound)
		}
		payload := authorization.DeleteTuplesPayload(authorization.Todo{ID: id, ListID: listID})
		return struct{}{}, unexpected(jobs.Enqueue(ctx, tx, authorization.DeleteTuplesKind, payload))
	}, unexpected)
	return err
}

func parentLink(todoID, listID uuid.UUID) authorization.ResourceRelation {
	return authorization.ResourceRelation{
		Child:    authorization.Todo{ID: todoID, ListID: listID},
		Relation: authorization.RelationParentList,
		Parent:   authorization.TodoList{ID: listID},
	}
}
