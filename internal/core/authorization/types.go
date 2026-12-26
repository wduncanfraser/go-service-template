// Package authorization is the relationship-based access control (ReBAC) boundary. Service is
// backend-agnostic; OpenFGAService implements it against an OpenFGA store whose model lives in
// fga/authorization-model.fga.
package authorization

import (
	"fmt"

	"github.com/google/uuid"
)

// ResourceType identifies a kind of resource without an id. ListResourceIDs needs a type to query,
// not an id it doesn't have yet. Every Resource implementation has a ResourceType.
type ResourceType int

// Resource types. Feature modules add one per resource type they authorize, and its name in ModelName.
const (
	TypeTodoList ResourceType = iota + 1
	TypeTodo
)

// ModelName is the type's name in the authorization model (fga/authorization-model.fga), e.g. todo_list.
func (t ResourceType) ModelName() string {
	switch t {
	case TypeTodoList:
		return "todo_list"
	case TypeTodo:
		return "todo"
	default:
		panic(fmt.Sprintf("authorization: unhandled resource type %d", t))
	}
}

// resourceTypes lists every ResourceType, for ResourceTypeNamed.
var resourceTypes = []ResourceType{TypeTodoList, TypeTodo}

// ResourceTypeNamed returns the type named name in the authorization model, and whether there is one.
func ResourceTypeNamed(name string) (ResourceType, bool) {
	for _, t := range resourceTypes {
		if t.ModelName() == name {
			return t, true
		}
	}
	return 0, false
}

// Resource identifies something a Permission is checked against and tuples are written about.
//
// The interface is closed (sealed) by its unexported method: only this package declares resources,
// so the OpenFGA mapping can switch over every case. gochecksumtype checks that it does.
//
//sumtype:decl
type Resource interface {
	ResourceID() uuid.UUID
	ResourceType() ResourceType
	sealedResource()
}

// TodoList is a todo list.
type TodoList struct{ ID uuid.UUID }

// ResourceID implements Resource.
func (r TodoList) ResourceID() uuid.UUID { return r.ID }

// ResourceType implements Resource.
func (TodoList) ResourceType() ResourceType { return TypeTodoList }
func (TodoList) sealedResource()            {}

// Todo is a todo inside a list.
//
// ListID is not part of the todo's resolved identity: a todo's permissions resolve through its real
// parent_list relationship, whatever ListID a caller supplies. It exists to build the structural
// tuple and is passed through to repository lookups, whose id + todo_list_id match is what actually
// rejects acting on a todo through the wrong list.
type Todo struct {
	ID     uuid.UUID
	ListID uuid.UUID
}

// ResourceID implements Resource.
func (r Todo) ResourceID() uuid.UUID { return r.ID }

// ResourceType implements Resource.
func (Todo) ResourceType() ResourceType { return TypeTodo }
func (Todo) sealedResource()            {}

// Permission is something checkable on a resource. Its Relation must exist in the backing model.
// Feature-specific permissions (e.g. can_share) can be declared as their own types.
type Permission interface {
	Relation() string
}

// CommonPermission covers the relations every resource type defines.
type CommonPermission string

// Common permissions.
const (
	CanRead   CommonPermission = "can_read"
	CanWrite  CommonPermission = "can_write"
	CanDelete CommonPermission = "can_delete"
)

// Relation implements Permission.
func (p CommonPermission) Relation() string { return string(p) }

// Relation names assigned by this template's services. They must match fga/authorization-model.fga.
const (
	RelationOwner      = "owner"
	RelationEditor     = "editor"
	RelationViewer     = "viewer"
	RelationParentList = "parent_list"
)

// Tuple is a relationship to write or delete: a UserRelation or a ResourceRelation. The interface is sealed like
// Resource, and gochecksumtype checks type switches over it.
//
//sumtype:decl
type Tuple interface{ sealedTuple() }

// UserRelation assigns a relation directly between a user and a resource (e.g. owner).
type UserRelation struct {
	UserID   string
	Relation string
	Resource Resource
}

func (UserRelation) sealedTuple() {}

// ResourceRelation links two resources (e.g. a todo's parent_list), so permissions are computed
// transitively instead of being assigned per resource.
type ResourceRelation struct {
	Child    Resource
	Relation string
	Parent   Resource
}

func (ResourceRelation) sealedTuple() {}
