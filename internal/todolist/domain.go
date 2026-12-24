// Package todolist is the todo-list feature: domain model, validation, repository, service and the
// HTTP handler for the /todo-lists endpoints.
package todolist

import (
	"time"

	"github.com/google/uuid"
)

// TodoList is the canonical todo list.
type TodoList struct {
	ID              uuid.UUID
	Name            string
	Description     *string
	CreatedByUserID string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Version         int64
}

// ForCreate is the input for creating a list.
type ForCreate struct {
	Name        string
	Description *string
}

// ForUpdate is the input for updating a list. A nil Description clears it.
type ForUpdate struct {
	ID          uuid.UUID
	Name        string
	Description *string
}

// forSave is what the repository persists.
type forSave struct {
	ID              uuid.UUID
	Name            string
	Description     *string
	CreatedByUserID string
}

func (c ForCreate) toSave(createdByUserID string) forSave {
	return forSave{ID: uuid.New(), Name: c.Name, Description: c.Description, CreatedByUserID: createdByUserID}
}

func (l TodoList) toSave() forSave {
	return forSave{ID: l.ID, Name: l.Name, Description: l.Description, CreatedByUserID: l.CreatedByUserID}
}

func (s forSave) apply(u ForUpdate) forSave {
	s.Name = u.Name
	s.Description = u.Description
	return s
}
