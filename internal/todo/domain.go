// Package todo is the todo feature: domain model, validation, repository, service and the HTTP
// handler for /todos and the /todo-lists/{list-id}/todos sub-resource endpoints.
package todo

import (
	"time"

	"github.com/google/uuid"
)

// Todo is the canonical todo item.
type Todo struct {
	ID              uuid.UUID
	Name            string
	CompletedAt     *time.Time
	TodoListID      uuid.UUID
	CreatedByUserID string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Version         int64
}

// ForCreate is the input for creating a todo.
type ForCreate struct {
	Name string
}

// ForUpdate is the input for updating a todo.
type ForUpdate struct {
	ID        uuid.UUID
	Name      string
	Completed bool
}

// Filter narrows a todo listing. A nil Completed means "any".
type Filter struct {
	Completed *bool
}

// forSave is what the repository persists.
type forSave struct {
	ID              uuid.UUID
	Name            string
	CompletedAt     *time.Time
	TodoListID      uuid.UUID
	CreatedByUserID string
}

func (c ForCreate) toSave(listID uuid.UUID, createdByUserID string) forSave {
	return forSave{ID: uuid.New(), Name: c.Name, TodoListID: listID, CreatedByUserID: createdByUserID}
}

func (t Todo) toSave() forSave {
	return forSave{
		ID:              t.ID,
		Name:            t.Name,
		CompletedAt:     t.CompletedAt,
		TodoListID:      t.TodoListID,
		CreatedByUserID: t.CreatedByUserID,
	}
}

// apply sets the name and completion. The completion time is kept if the todo was already
// completed, so re-completing doesn't move it.
func (s forSave) apply(u ForUpdate, now time.Time) forSave {
	s.Name = u.Name
	switch {
	case !u.Completed:
		s.CompletedAt = nil
	case s.CompletedAt == nil:
		s.CompletedAt = &now
	}
	return s
}
