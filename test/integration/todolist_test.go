//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/core/api"
	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
)

func createList(t *testing.T, c *client, name string) genapi.TodoListResponse {
	t.Helper()
	var list genapi.TodoListResponse
	resp := c.do(http.MethodPost, "/todo-lists", genapi.CreateTodoListRequest{Name: name}, &list)
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	return list
}

func createTodo(t *testing.T, c *client, listID, name string) genapi.TodoResponse {
	t.Helper()
	var todo genapi.TodoResponse
	resp := c.do(http.MethodPost, "/todo-lists/"+listID+"/todos", genapi.CreateTodoRequest{Name: name}, &todo)
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	return todo
}

// signedIn empties the tables and returns a client for the default test user: the start of most subtests.
func signedIn(t *testing.T) *client {
	t.Helper()
	resetDB(t)
	return newClient(t, defaultTestUser)
}

func TestTodoListCreate(t *testing.T) {
	t.Run("creates a todo list", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Groceries")
		assert.Equal(t, "Groceries", list.Name)
		assert.Nil(t, list.Description)
		assert.Equal(t, defaultTestUser, list.CreatedBy)
		assert.NotEmpty(t, list.ID)
		assert.Contains(t, fgaTuples(t, "todo_list:"+list.ID, "", ""), "user:"+defaultTestUser+"|owner|todo_list:"+list.ID)
	})

	t.Run("creates a todo list with description", func(t *testing.T) {
		c := signedIn(t)
		desc := "Weekly shop"
		var list genapi.TodoListResponse
		resp := c.do(http.MethodPost, "/todo-lists", genapi.CreateTodoListRequest{Name: "Shop", Description: &desc}, &list)
		require.Equal(t, http.StatusCreated, resp.StatusCode)
		require.NotNil(t, list.Description)
		assert.Equal(t, desc, *list.Description)
	})

	t.Run("returns 400 for empty name (schema minLength)", func(t *testing.T) {
		c := signedIn(t)
		var problem genapi.ProblemDetails
		resp := c.do(http.MethodPost, "/todo-lists", genapi.CreateTodoListRequest{Name: ""}, &problem)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Equal(t, api.ProblemContentType, resp.Header.Get("Content-Type"))
		assert.Equal(t, api.TypeBadRequest, problem.Type)
	})

	t.Run("returns 400 for a missing required field", func(t *testing.T) {
		c := signedIn(t)
		resp := c.do(http.MethodPost, "/todo-lists", map[string]any{"description": "no name"}, nil)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})

	t.Run("returns 400 for a name over the length limit", func(t *testing.T) {
		c := signedIn(t)
		var problem genapi.ProblemDetails
		resp := c.do(http.MethodPost, "/todo-lists", genapi.CreateTodoListRequest{Name: strings.Repeat("x", 256)}, &problem)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Equal(t, api.TypeBadRequest, problem.Type)
		require.NotNil(t, problem.Errors)
		pointer := "/name"
		want := genapi.ErrorItem{Pointer: &pointer, Code: "INVALID_SIZE", Detail: "Does not meet the length constraint."}
		assert.Equal(t, []genapi.ErrorItem{want}, *problem.Errors)
		assert.True(t, strings.HasPrefix(problem.Instance, "urn:request:"))
	})

	t.Run("returns 400 for an empty description", func(t *testing.T) {
		c := signedIn(t)
		empty := ""
		resp := c.do(http.MethodPost, "/todo-lists", genapi.CreateTodoListRequest{Name: "x", Description: &empty}, nil)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})

	t.Run("returns 401 without a session cookie", func(t *testing.T) {
		var problem genapi.ProblemDetails
		resp := anonymousClient(t).do(http.MethodPost, "/todo-lists", genapi.CreateTodoListRequest{Name: "x"}, &problem)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, api.TypeUnauthorized, problem.Type)
		assert.Equal(t, api.MessageAuthenticationRequired, problem.Detail)
	})

	t.Run("returns 401 with a forged session cookie", func(t *testing.T) {
		forged := anonymousClient(t)
		forged.cookie = testCookieName + "=someid/deadbeef"
		resp := forged.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})
}

func TestTodoListListing(t *testing.T) {
	// Each subtest lists as a user of its own, so lists other tests shared in OpenFGA never count.
	listUser := func(t *testing.T) *client {
		t.Helper()
		resetDB(t)
		return newClient(t, "list-user-"+uuid.NewString())
	}

	t.Run("is empty, with pagination for no rows", func(t *testing.T) {
		c := listUser(t)
		var empty genapi.ListTodoListsResponse
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/todo-lists", nil, &empty).StatusCode)
		assert.Empty(t, empty.Data)
		assert.Equal(t, genapi.PaginationMetadata{Page: 1, PageSize: 20, TotalPages: 0, TotalRows: 0}, empty.Pagination)
	})

	t.Run("lists the user's lists, oldest first", func(t *testing.T) {
		c := listUser(t)
		first := createList(t, c, "First")
		createList(t, c, "Second")

		var all genapi.ListTodoListsResponse
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/todo-lists", nil, &all).StatusCode)
		require.Len(t, all.Data, 2)
		assert.Equal(t, first.ID, all.Data[0].ID, "oldest first")
	})

	t.Run("pageSize limits the page and sets the pagination", func(t *testing.T) {
		c := listUser(t)
		createList(t, c, "First")
		createList(t, c, "Second")

		var paged genapi.ListTodoListsResponse
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/todo-lists?pageSize=1", nil, &paged).StatusCode)
		assert.Len(t, paged.Data, 1)
		assert.Equal(t, genapi.PaginationMetadata{Page: 1, PageSize: 1, TotalPages: 2, TotalRows: 2}, paged.Pagination)
	})

	t.Run("rejects out-of-range and malformed paging", func(t *testing.T) {
		c := listUser(t)
		for _, q := range []string{"pageSize=0", "pageSize=101", "page=0", "pageSize=abc"} {
			assert.Equal(t, http.StatusBadRequest, c.do(http.MethodGet, "/todo-lists?"+q, nil, nil).StatusCode, q)
		}
	})
}

func TestTodoListGet(t *testing.T) {
	t.Run("returns the list", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Original")

		var got genapi.TodoListResponse
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/todo-lists/"+list.ID, nil, &got).StatusCode)
		assert.Equal(t, list, got)
	})

	t.Run("404 for unknown and malformed ids", func(t *testing.T) {
		c := signedIn(t)
		var problem genapi.ProblemDetails
		resp := c.do(http.MethodGet, "/todo-lists/"+uuid.NewString(), nil, &problem)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
		assert.Equal(t, api.TypeNotFound, problem.Type)
		assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, "/todo-lists/not-a-uuid", nil, nil).StatusCode)
	})

	t.Run("404 for another user's list", func(t *testing.T) {
		list := createList(t, signedIn(t), "Original")
		other := newClient(t, secondTestUser)
		assert.Equal(t, http.StatusNotFound, other.do(http.MethodGet, "/todo-lists/"+list.ID, nil, nil).StatusCode)
	})
}

func TestTodoListUpdate(t *testing.T) {
	t.Run("updates the name and clears the description with null", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Original")

		desc := "to be cleared"
		var updated genapi.TodoListResponse
		resp := c.do(http.MethodPut, "/todo-lists/"+list.ID,
			genapi.UpdateTodoListRequest{Name: "Renamed", Description: &desc}, &updated)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "Renamed", updated.Name)

		var cleared genapi.TodoListResponse
		resp = c.do(http.MethodPut, "/todo-lists/"+list.ID, map[string]any{"name": "Renamed", "description": nil}, &cleared)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Nil(t, cleared.Description)
		assert.False(t, cleared.UpdatedAt.Before(cleared.CreatedAt))
	})

	t.Run("404 for an unknown list", func(t *testing.T) {
		resp := signedIn(t).do(http.MethodPut, "/todo-lists/"+uuid.NewString(), genapi.UpdateTodoListRequest{Name: "x"}, nil)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})
}

func TestTodoListDelete(t *testing.T) {
	t.Run("cascades todos and removes every tuple", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Original")
		todo := createTodo(t, c, list.ID, "child")
		grant(t, secondTestUser, "viewer", list.ID)

		require.Equal(t, http.StatusNoContent, c.do(http.MethodDelete, "/todo-lists/"+list.ID, nil, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, "/todo-lists/"+list.ID, nil, nil).StatusCode)

		var count int
		require.NoError(t, env.app.Pool.QueryRow(t.Context(), "SELECT count(*) FROM todo WHERE id = $1", todo.ID).Scan(&count))
		assert.Zero(t, count)
		// The tuples go when the job committed with the delete runs.
		assert.Len(t, fgaTuples(t, "todo_list:"+list.ID, "", ""), 2, "owner and viewer, until the job runs")
		assert.Equal(t, 1, jobCount(t, authorization.DeleteTuplesKind))
		runDueJobs(t)
		assert.Zero(t, jobCount(t, authorization.DeleteTuplesKind))
		assert.Empty(t, fgaTuples(t, "todo_list:"+list.ID, "", ""))
		assert.Empty(t, fgaTuples(t, "todo:", "todo_list:"+list.ID, "parent_list"))
	})

	t.Run("404 for a list already deleted, enqueuing nothing", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Original")
		require.Equal(t, http.StatusNoContent, c.do(http.MethodDelete, "/todo-lists/"+list.ID, nil, nil).StatusCode)
		runDueJobs(t)

		assert.Equal(t, http.StatusNotFound, c.do(http.MethodDelete, "/todo-lists/"+list.ID, nil, nil).StatusCode)
		assert.Zero(t, jobCount(t, authorization.DeleteTuplesKind), "a failed delete enqueues nothing")
	})
}

// sharedList empties the tables, then has the default user create a list with one todo and grant relation on it to
// a new user. It returns the owner's client, the member's client, the list and the todo.
func sharedList(
	t *testing.T, relation string,
) (owner, member *client, list genapi.TodoListResponse, todo genapi.TodoResponse) {
	t.Helper()
	owner = signedIn(t)
	memberID := relation + "-" + uuid.NewString()
	member = newClient(t, memberID)
	list = createList(t, owner, "Shared")
	todo = createTodo(t, owner, list.ID, "Shared todo")
	grant(t, memberID, relation, list.ID)
	return owner, member, list, todo
}

func TestTodoListSharing(t *testing.T) {
	t.Run("listings include lists shared with the user", func(t *testing.T) {
		owner, viewer, list, todo := sharedList(t, "viewer")
		createList(t, owner, "Not shared")

		var lists genapi.ListTodoListsResponse
		require.Equal(t, http.StatusOK, viewer.do(http.MethodGet, "/todo-lists", nil, &lists).StatusCode)
		require.Len(t, lists.Data, 1)
		assert.Equal(t, list.ID, lists.Data[0].ID)

		var todos genapi.ListTodosResponse
		require.Equal(t, http.StatusOK, viewer.do(http.MethodGet, "/todos", nil, &todos).StatusCode)
		require.Len(t, todos.Data, 1)
		assert.Equal(t, todo.ID, todos.Data[0].ID)
	})

	t.Run("a viewer can read but not change anything", func(t *testing.T) {
		_, viewer, list, todo := sharedList(t, "viewer")
		todoPath := "/todo-lists/" + list.ID + "/todos/" + todo.ID
		assert.Equal(t, http.StatusOK, viewer.do(http.MethodGet, "/todo-lists/"+list.ID, nil, nil).StatusCode)
		assert.Equal(t, http.StatusOK, viewer.do(http.MethodGet, todoPath, nil, nil).StatusCode)

		var problem genapi.ProblemDetails
		resp := viewer.do(http.MethodPut, "/todo-lists/"+list.ID, genapi.UpdateTodoListRequest{Name: "hijack"}, &problem)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.Equal(t, api.TypeForbidden, problem.Type)
		assert.Equal(t, fmt.Sprintf("Forbidden: missing 'can_write' on listId=%s", list.ID), problem.Detail)

		assert.Equal(t, http.StatusForbidden, viewer.do(http.MethodDelete, "/todo-lists/"+list.ID, nil, nil).StatusCode)
		assert.Equal(t, http.StatusForbidden,
			viewer.do(http.MethodPost, "/todo-lists/"+list.ID+"/todos", genapi.CreateTodoRequest{Name: "x"}, nil).StatusCode)
		assert.Equal(t, http.StatusForbidden,
			viewer.do(http.MethodPut, todoPath, genapi.UpdateTodoRequest{Name: "x", Completed: true}, nil).StatusCode)
		assert.Equal(t, http.StatusForbidden, viewer.do(http.MethodDelete, todoPath, nil, nil).StatusCode)
	})

	t.Run("an editor can write but not delete", func(t *testing.T) {
		_, editor, list, todo := sharedList(t, "editor")
		todoPath := "/todo-lists/" + list.ID + "/todos/" + todo.ID

		var renamed genapi.TodoListResponse
		resp := editor.do(http.MethodPut, "/todo-lists/"+list.ID, genapi.UpdateTodoListRequest{Name: "Renamed"}, &renamed)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "Renamed", renamed.Name)
		createTodo(t, editor, list.ID, "Added by the editor")
		assert.Equal(t, http.StatusOK,
			editor.do(http.MethodPut, todoPath, genapi.UpdateTodoRequest{Name: "Done", Completed: true}, nil).StatusCode)

		var problem genapi.ProblemDetails
		resp = editor.do(http.MethodDelete, "/todo-lists/"+list.ID, nil, &problem)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.Equal(t, fmt.Sprintf("Forbidden: missing 'can_delete' on listId=%s", list.ID), problem.Detail)
		assert.Equal(t, http.StatusForbidden, editor.do(http.MethodDelete, todoPath, nil, nil).StatusCode)
	})
}
