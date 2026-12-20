package todolist

import (
	"context"
	"errors"

	"github.com/wduncanfraser/go-service-template/internal/authn"
	"github.com/wduncanfraser/go-service-template/internal/core/api"
	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/core/validation"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
)

// Handler implements the /todo-lists operations of the generated StrictServerInterface. It maps
// between API contracts and domain types and turns service errors into Problem Details.
type Handler struct {
	svc *Service
}

// NewHandler returns a Handler.
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// ListTodoLists handles GET /todo-lists.
func (h *Handler) ListTodoLists(
	ctx context.Context,
	req genapi.ListTodoListsRequestObject,
) (genapi.ListTodoListsResponseObject, error) {
	userID, err := authn.RequireUserID(ctx)
	if err != nil {
		return nil, err
	}
	size, number, err := api.PageParams(req.Params.PageSize, req.Params.Page)
	if err != nil {
		return nil, err
	}
	page, err := h.svc.List(ctx, userID, size, number)
	if err != nil {
		return nil, mapError(err)
	}
	return genapi.ListTodoLists200JSONResponse{ListTodoListsResponseJSONResponse: pageToContract(page)}, nil
}

// CreateTodoList handles POST /todo-lists.
func (h *Handler) CreateTodoList(
	ctx context.Context,
	req genapi.CreateTodoListRequestObject,
) (genapi.CreateTodoListResponseObject, error) {
	userID, err := authn.RequireUserID(ctx)
	if err != nil {
		return nil, err
	}
	list, err := h.svc.Create(ctx, userID, ForCreate{Name: req.Body.Name, Description: req.Body.Description})
	if err != nil {
		return nil, mapError(err)
	}
	return genapi.CreateTodoList201JSONResponse(toContract(list)), nil
}

// GetTodoList handles GET /todo-lists/{list-id}.
func (h *Handler) GetTodoList(
	ctx context.Context,
	req genapi.GetTodoListRequestObject,
) (genapi.GetTodoListResponseObject, error) {
	userID, err := authn.RequireUserID(ctx)
	if err != nil {
		return nil, err
	}
	id, err := api.ParseID(req.ListID, api.TodoListNotFoundMessage)
	if err != nil {
		return nil, err
	}
	list, err := h.svc.Get(ctx, userID, id)
	if err != nil {
		return nil, mapError(err)
	}
	return genapi.GetTodoList200JSONResponse(toContract(list)), nil
}

// UpdateTodoList handles PUT /todo-lists/{list-id}.
func (h *Handler) UpdateTodoList(
	ctx context.Context,
	req genapi.UpdateTodoListRequestObject,
) (genapi.UpdateTodoListResponseObject, error) {
	userID, err := authn.RequireUserID(ctx)
	if err != nil {
		return nil, err
	}
	id, err := api.ParseID(req.ListID, api.TodoListNotFoundMessage)
	if err != nil {
		return nil, err
	}
	list, err := h.svc.Update(ctx, userID, ForUpdate{ID: id, Name: req.Body.Name, Description: req.Body.Description})
	if err != nil {
		return nil, mapError(err)
	}
	return genapi.UpdateTodoList200JSONResponse(toContract(list)), nil
}

// DeleteTodoList handles DELETE /todo-lists/{list-id}.
func (h *Handler) DeleteTodoList(
	ctx context.Context,
	req genapi.DeleteTodoListRequestObject,
) (genapi.DeleteTodoListResponseObject, error) {
	userID, err := authn.RequireUserID(ctx)
	if err != nil {
		return nil, err
	}
	id, err := api.ParseID(req.ListID, api.TodoListNotFoundMessage)
	if err != nil {
		return nil, err
	}
	if err := h.svc.Delete(ctx, userID, id); err != nil {
		return nil, mapError(err)
	}
	return genapi.DeleteTodoList204Response{}, nil
}

// mapError turns service errors into Problem Details. Anything unrecognized passes through and
// renders as a 500.
func mapError(err error) error {
	var notFound *NotFoundError
	var forbidden *authorization.ForbiddenError
	var invalid validation.Errors
	switch {
	case errors.As(err, &notFound):
		return api.NotFound(api.TodoListNotFoundMessage(notFound.ID.String()))
	case errors.As(err, &forbidden):
		return api.Forbidden(api.ForbiddenMessage(forbidden))
	case errors.As(err, &invalid):
		return api.ValidationFailed(invalid)
	default:
		return err
	}
}

func toContract(l TodoList) genapi.TodoListResponse {
	return genapi.TodoListResponse{
		ID:          l.ID.String(),
		Name:        l.Name,
		Description: l.Description,
		CreatedBy:   l.CreatedByUserID,
		CreatedAt:   l.CreatedAt,
		UpdatedAt:   l.UpdatedAt,
	}
}

func pageToContract(p domain.Page[TodoList]) genapi.ListTodoListsResponseJSONResponse {
	return genapi.ListTodoListsResponseJSONResponse{
		Data:       domain.MapPage(p, toContract).Data,
		Pagination: api.PaginationToContract(p),
	}
}
