//go:build integration

package integration

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
)

// todoInList empties the tables, then has the default user create a list with one todo. It returns the client, the
// list, the todo and the list's todos path.
func todoInList(t *testing.T) (c *client, list genapi.TodoListResponse, todo genapi.TodoResponse, base string) {
	t.Helper()
	c = signedIn(t)
	list = createList(t, c, "Chores")
	todo = createTodo(t, c, list.ID, "Cook dinner")
	return c, list, todo, "/todo-lists/" + list.ID + "/todos"
}

func TestTodoCreate(t *testing.T) {
	t.Run("creates a todo in the list, linked to it in OpenFGA", func(t *testing.T) {
		_, list, todo, _ := todoInList(t)
		assert.Equal(t, list.ID, todo.TodoListID)
		assert.False(t, todo.Completed)
		assert.Nil(t, todo.CompletedAt)
		assert.Contains(t, fgaTuples(t, "todo:"+todo.ID, "", ""), "todo_list:"+list.ID+"|parent_list|todo:"+todo.ID)
	})

	t.Run("rejects empty and missing names, and unknown lists", func(t *testing.T) {
		c, _, _, base := todoInList(t)
		assert.Equal(t, http.StatusBadRequest, c.do(http.MethodPost, base, genapi.CreateTodoRequest{Name: ""}, nil).StatusCode)
		assert.Equal(t, http.StatusBadRequest, c.do(http.MethodPost, base, map[string]any{}, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound,
			c.do(http.MethodPost, "/todo-lists/"+uuid.NewString()+"/todos", genapi.CreateTodoRequest{Name: "x"}, nil).StatusCode)
	})

	t.Run("404 for a list deleted before its tuples", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Chores")
		require.Equal(t, http.StatusNoContent, c.do(http.MethodDelete, "/todo-lists/"+list.ID, nil, nil).StatusCode)

		// The list's tuples stay until the job runs, so the permission check passes and the insert finds no list.
		require.Equal(t, 1, jobCount(t, authorization.DeleteTuplesKind))
		resp := c.do(http.MethodPost, "/todo-lists/"+list.ID+"/todos", genapi.CreateTodoRequest{Name: "x"}, nil)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})
}

func TestTodoGet(t *testing.T) {
	t.Run("returns the todo, and 404 for unknown todos and lists", func(t *testing.T) {
		c, _, todo, base := todoInList(t)
		var got genapi.TodoResponse
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, base+"/"+todo.ID, nil, &got).StatusCode)
		assert.Equal(t, todo.ID, got.ID)
		assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, base+"/"+uuid.NewString(), nil, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound,
			c.do(http.MethodGet, "/todo-lists/"+uuid.NewString()+"/todos/"+todo.ID, nil, nil).StatusCode)
	})

	t.Run("a todo can't be reached through another list the user owns", func(t *testing.T) {
		c, _, todo, _ := todoInList(t)
		other := createList(t, c, "Other")
		resp := c.do(http.MethodGet, "/todo-lists/"+other.ID+"/todos/"+todo.ID, nil, nil)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})
}

func TestTodoUpdate(t *testing.T) {
	t.Run("completes, keeps the completion time, and un-completes", func(t *testing.T) {
		c, _, todo, base := todoInList(t)
		var done genapi.TodoResponse
		resp := c.do(http.MethodPut, base+"/"+todo.ID, genapi.UpdateTodoRequest{Name: "Cook lunch", Completed: true}, &done)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "Cook lunch", done.Name)
		assert.True(t, done.Completed)
		require.NotNil(t, done.CompletedAt)

		var again genapi.TodoResponse
		c.do(http.MethodPut, base+"/"+todo.ID, genapi.UpdateTodoRequest{Name: "Cook lunch", Completed: true}, &again)
		require.NotNil(t, again.CompletedAt)
		assert.True(t, done.CompletedAt.Equal(*again.CompletedAt))

		var undone genapi.TodoResponse
		c.do(http.MethodPut, base+"/"+todo.ID, genapi.UpdateTodoRequest{Name: "Cook lunch", Completed: false}, &undone)
		assert.False(t, undone.Completed)
		assert.Nil(t, undone.CompletedAt)
	})

	t.Run("requires completed, and 404 for unknown todos", func(t *testing.T) {
		c, _, todo, base := todoInList(t)
		assert.Equal(t, http.StatusBadRequest, c.do(http.MethodPut, base+"/"+todo.ID, map[string]any{"name": "x"}, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound,
			c.do(http.MethodPut, base+"/"+uuid.NewString(), genapi.UpdateTodoRequest{Name: "x"}, nil).StatusCode)
	})
}

func TestTodoDelete(t *testing.T) {
	t.Run("removes the row and its parent_list tuple", func(t *testing.T) {
		c, _, todo, base := todoInList(t)
		require.Equal(t, http.StatusNoContent, c.do(http.MethodDelete, base+"/"+todo.ID, nil, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, base+"/"+todo.ID, nil, nil).StatusCode)
		assert.Len(t, fgaTuples(t, "todo:"+todo.ID, "", ""), 1, "the parent_list link, until the job runs")
		assert.Equal(t, 1, jobCount(t, authorization.DeleteTuplesKind))
		runDueJobs(t)
		assert.Empty(t, fgaTuples(t, "todo:"+todo.ID, "", ""))
	})

	t.Run("404 for a todo already deleted, enqueuing nothing", func(t *testing.T) {
		c, _, todo, base := todoInList(t)
		require.Equal(t, http.StatusNoContent, c.do(http.MethodDelete, base+"/"+todo.ID, nil, nil).StatusCode)
		runDueJobs(t)

		assert.Equal(t, http.StatusNotFound, c.do(http.MethodDelete, base+"/"+todo.ID, nil, nil).StatusCode)
		assert.Zero(t, jobCount(t, authorization.DeleteTuplesKind))
	})
}

// todoListing is the data the listing subtests share: two lists of the user's, three todos (a1 completed), and
// another user's list and todo, which never appear.
type todoListing struct {
	c            *client
	listA, listB genapi.TodoListResponse
	a1, b1       genapi.TodoResponse
	otherList    genapi.TodoListResponse
}

func newTodoListing(t *testing.T) todoListing {
	t.Helper()
	resetDB(t)
	// A user of its own, so lists other tests shared in OpenFGA never count.
	c := newClient(t, "todos-user-"+uuid.NewString())
	l := todoListing{c: c, listA: createList(t, c, "A"), listB: createList(t, c, "B")}
	l.a1 = createTodo(t, c, l.listA.ID, "a1")
	createTodo(t, c, l.listA.ID, "a2")
	l.b1 = createTodo(t, c, l.listB.ID, "b1")
	c.do(http.MethodPut, "/todo-lists/"+l.listA.ID+"/todos/"+l.a1.ID, genapi.UpdateTodoRequest{Name: "a1", Completed: true}, nil)

	other := newClient(t, "other-"+uuid.NewString())
	l.otherList = createList(t, other, "Theirs")
	createTodo(t, other, l.otherList.ID, "not mine")
	return l
}

func TestTodoListing(t *testing.T) {
	t.Run("is empty for a user with no todos", func(t *testing.T) {
		resetDB(t)
		var empty genapi.ListTodosResponse
		c := newClient(t, "todos-user-"+uuid.NewString())
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/todos", nil, &empty).StatusCode)
		assert.Empty(t, empty.Data)
	})

	cases := []struct {
		name  string
		query string
		want  int
	}{
		{"lists every todo of the user's, and no one else's", "", 3},
		{"completed=true lists only completed todos", "?completed=true", 1},
		{"completed=false lists only open todos", "?completed=false", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := newTodoListing(t)
			var page genapi.ListTodosResponse
			require.Equal(t, http.StatusOK, l.c.do(http.MethodGet, "/todos"+tc.query, nil, &page).StatusCode)
			assert.Len(t, page.Data, tc.want)
			assert.Equal(t, int64(tc.want), page.Pagination.TotalRows)
		})
	}

	t.Run("pages", func(t *testing.T) {
		l := newTodoListing(t)
		var paged genapi.ListTodosResponse
		l.c.do(http.MethodGet, "/todos?pageSize=1&page=2", nil, &paged)
		assert.Len(t, paged.Data, 1)
		assert.Equal(t, genapi.PaginationMetadata{Page: 2, PageSize: 1, TotalPages: 3, TotalRows: 3}, paged.Pagination)
	})

	t.Run("a list's listing is isolated and filterable", func(t *testing.T) {
		l := newTodoListing(t)
		var inB genapi.ListTodosResponse
		require.Equal(t, http.StatusOK, l.c.do(http.MethodGet, "/todo-lists/"+l.listB.ID+"/todos", nil, &inB).StatusCode)
		require.Len(t, inB.Data, 1)
		assert.Equal(t, l.b1.ID, inB.Data[0].ID)

		var completedInA genapi.ListTodosResponse
		l.c.do(http.MethodGet, "/todo-lists/"+l.listA.ID+"/todos?completed=true", nil, &completedInA)
		require.Len(t, completedInA.Data, 1)
		assert.Equal(t, l.a1.ID, completedInA.Data[0].ID)

		assert.Equal(t, http.StatusNotFound,
			l.c.do(http.MethodGet, "/todo-lists/"+uuid.NewString()+"/todos", nil, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound,
			l.c.do(http.MethodGet, "/todo-lists/"+l.otherList.ID+"/todos", nil, nil).StatusCode)
	})
}
