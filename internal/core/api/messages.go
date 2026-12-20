package api

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
)

// TodoNotFoundMessage is the shared 404 detail for a todo.
func TodoNotFoundMessage(todoID string) string { return "Todo not found: todoId=" + todoID }

// TodoListNotFoundMessage is the shared 404 detail for a todo list.
func TodoListNotFoundMessage(listID string) string { return "Todo list not found: listId=" + listID }

// ForbiddenMessage is the shared 403 detail, so every handler words it the same way.
func ForbiddenMessage(e *authorization.ForbiddenError) string {
	return fmt.Sprintf("Forbidden: missing '%s' on %s", e.Permission.Relation(), idLabel(e.Resource))
}

func idLabel(r authorization.Resource) string {
	switch r := r.(type) {
	case authorization.TodoList:
		return "listId=" + r.ID.String()
	case authorization.Todo:
		return "todoId=" + r.ID.String()
	default:
		return "id=" + r.ResourceID().String()
	}
}

// ParseID parses a path id. A malformed id can't name an existing resource, so it is reported as the
// caller's not-found problem rather than a 400, matching the Kotlin template.
func ParseID(raw string, notFound func(string) string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, NotFound(notFound(raw))
	}
	return id, nil
}
