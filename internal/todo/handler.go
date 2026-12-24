package todo

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/wduncanfraser/go-service-template/internal/authn"
	"github.com/wduncanfraser/go-service-template/internal/core/api"
	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/core/validation"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
)

// Handler implements the todo operations of the generated StrictServerInterface: GET /todos and the
// /todo-lists/{list-id}/todos sub-resource endpoints. Every operation goes straight to Service,
// which does its own authorization.
type Handler struct {
	svc *Service
}

// NewHandler returns a Handler.
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// ListTodos handles GET /todos.
func (h *Handler) ListTodos(
	ctx context.Context,
	req genapi.ListTodosRequestObject,
) (genapi.ListTodosResponseObject, error) {
	userID, err := authn.RequireUserID(ctx)
	if err != nil {
		return nil, err
	}
	size, number, err := api.PageParams(req.Params.PageSize, req.Params.Page)
	if err != nil {
		return nil, err
	}
	page, err := h.svc.ListAll(ctx, userID, Filter{Completed: req.Params.Completed}, size, number)
	if err != nil {
		return nil, mapError(err)
	}
	return genapi.ListTodos200JSONResponse{ListTodosResponseJSONResponse: pageToContract(page)}, nil
}

// ListTodosInList handles GET /todo-lists/{list-id}/todos.
func (h *Handler) ListTodosInList(
	ctx context.Context,
	req genapi.ListTodosInListRequestObject,
) (genapi.ListTodosInListResponseObject, error) {
	userID, listID, err := principalAndList(ctx, req.ListID)
	if err != nil {
		return nil, err
	}
	size, number, err := api.PageParams(req.Params.PageSize, req.Params.Page)
	if err != nil {
		return nil, err
	}
	page, err := h.svc.ListByList(ctx, userID, listID, Filter{Completed: req.Params.Completed}, size, number)
	if err != nil {
		return nil, mapError(err)
	}
	return genapi.ListTodosInList200JSONResponse{ListTodosResponseJSONResponse: pageToContract(page)}, nil
}

// CreateTodoInList handles POST /todo-lists/{list-id}/todos.
func (h *Handler) CreateTodoInList(
	ctx context.Context,
	req genapi.CreateTodoInListRequestObject,
) (genapi.CreateTodoInListResponseObject, error) {
	userID, listID, err := principalAndList(ctx, req.ListID)
	if err != nil {
		return nil, err
	}
	idem, err := idempotency.NewRequest(ctx, userID, req.Params.IdempotencyKey, http.StatusCreated, render)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.Create(ctx, userID, listID, ForCreate{Name: req.Body.Name}, idem)
	if err != nil {
		return nil, mapError(err)
	}
	if out.Response != nil {
		return api.StoredResponse(*out.Response), nil
	}
	return genapi.CreateTodoInList201JSONResponse{
		Body: toContract(out.Value), Headers: genapi.CreateTodoInList201ResponseHeaders{ETag: api.ETag(out.Value.Version)},
	}, nil
}

// GetTodoInList handles GET /todo-lists/{list-id}/todos/{todo-id}.
func (h *Handler) GetTodoInList(
	ctx context.Context,
	req genapi.GetTodoInListRequestObject,
) (genapi.GetTodoInListResponseObject, error) {
	userID, listID, err := principalAndList(ctx, req.ListID)
	if err != nil {
		return nil, err
	}
	id, err := api.ParseID(req.TodoID, api.TodoNotFoundMessage)
	if err != nil {
		return nil, err
	}
	t, err := h.svc.Get(ctx, userID, listID, id)
	if err != nil {
		return nil, mapError(err)
	}
	return genapi.GetTodoInList200JSONResponse{
		Body: toContract(t), Headers: genapi.GetTodoInList200ResponseHeaders{ETag: api.ETag(t.Version)},
	}, nil
}

// UpdateTodoInList handles PUT /todo-lists/{list-id}/todos/{todo-id}.
func (h *Handler) UpdateTodoInList(
	ctx context.Context,
	req genapi.UpdateTodoInListRequestObject,
) (genapi.UpdateTodoInListResponseObject, error) {
	userID, listID, err := principalAndList(ctx, req.ListID)
	if err != nil {
		return nil, err
	}
	id, err := api.ParseID(req.TodoID, api.TodoNotFoundMessage)
	if err != nil {
		return nil, err
	}
	in := ForUpdate{ID: id, Name: req.Body.Name, Completed: req.Body.Completed}
	t, err := h.svc.Update(ctx, userID, listID, in, api.ParseIfMatch(req.Params.IfMatch))
	if err != nil {
		return nil, mapError(err)
	}
	return genapi.UpdateTodoInList200JSONResponse{
		Body: toContract(t), Headers: genapi.UpdateTodoInList200ResponseHeaders{ETag: api.ETag(t.Version)},
	}, nil
}

// DeleteTodoInList handles DELETE /todo-lists/{list-id}/todos/{todo-id}.
func (h *Handler) DeleteTodoInList(
	ctx context.Context,
	req genapi.DeleteTodoInListRequestObject,
) (genapi.DeleteTodoInListResponseObject, error) {
	userID, listID, err := principalAndList(ctx, req.ListID)
	if err != nil {
		return nil, err
	}
	id, err := api.ParseID(req.TodoID, api.TodoNotFoundMessage)
	if err != nil {
		return nil, err
	}
	if err := h.svc.Delete(ctx, userID, listID, id, api.ParseIfMatch(req.Params.IfMatch)); err != nil {
		return nil, mapError(err)
	}
	return genapi.DeleteTodoInList204Response{}, nil
}

func principalAndList(ctx context.Context, rawListID string) (string, uuid.UUID, error) {
	userID, err := authn.RequireUserID(ctx)
	if err != nil {
		return "", uuid.Nil, err
	}
	listID, err := api.ParseID(rawListID, api.TodoListNotFoundMessage)
	if err != nil {
		return "", uuid.Nil, err
	}
	return userID, listID, nil
}

// mapError turns service errors into Problem Details. Anything unrecognized passes through and
// renders as a 500.
func mapError(err error) error {
	var notFound *NotFoundError
	var listNotFound *ListNotFoundError
	var forbidden *authorization.ForbiddenError
	var invalid validation.Errors
	switch {
	case errors.As(err, &notFound):
		return api.NotFound(api.TodoNotFoundMessage(notFound.ID.String()))
	case errors.As(err, &listNotFound):
		return api.NotFound(api.TodoListNotFoundMessage(listNotFound.ID.String()))
	case errors.As(err, &forbidden):
		return api.Forbidden(api.ForbiddenMessage(forbidden))
	case errors.As(err, &invalid):
		return api.ValidationFailed(invalid)
	case errors.Is(err, idempotency.ErrKeyReused):
		return api.IdempotencyKeyReused(err)
	case errors.Is(err, domain.ErrPreconditionFailed):
		return api.PreconditionFailed(err)
	default:
		return err
	}
}

// render is the body of a create's 201, as an idempotency key stores it.
func render(t Todo) any { return toContract(t) }

func toContract(t Todo) genapi.TodoResponse {
	return genapi.TodoResponse{
		ID:          t.ID.String(),
		TodoListID:  t.TodoListID.String(),
		Name:        t.Name,
		Completed:   t.CompletedAt != nil,
		CompletedAt: t.CompletedAt,
		CreatedBy:   t.CreatedByUserID,
		CreatedAt:   t.CreatedAt,
		UpdatedAt:   t.UpdatedAt,
		Version:     t.Version,
	}
}

func pageToContract(p domain.Page[Todo]) genapi.ListTodosResponseJSONResponse {
	return genapi.ListTodosResponseJSONResponse{
		Data:       domain.MapPage(p, toContract).Data,
		Pagination: api.PaginationToContract(p),
	}
}
