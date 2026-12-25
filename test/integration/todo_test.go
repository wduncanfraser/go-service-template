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

func TestTodoInList(t *testing.T) {
	resetDB(t)
	c := newClient(t, defaultTestUser)
	list := createList(t, c, "Chores")
	base := "/todo-lists/" + list.ID + "/todos"

	todo := createTodo(t, c, list.ID, "Cook dinner")
	assert.Equal(t, list.ID, todo.TodoListID)
	assert.False(t, todo.Completed)
	assert.Nil(t, todo.CompletedAt)
	assert.Contains(t, fgaTuples(t, "todo:"+todo.ID, "", ""), "todo_list:"+list.ID+"|parent_list|todo:"+todo.ID)

	t.Run("create rejects empty and missing names, and unknown lists", func(t *testing.T) {
		assert.Equal(t, http.StatusBadRequest, c.do(http.MethodPost, base, genapi.CreateTodoRequest{Name: ""}, nil).StatusCode)
		assert.Equal(t, http.StatusBadRequest, c.do(http.MethodPost, base, map[string]any{}, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound,
			c.do(http.MethodPost, "/todo-lists/"+uuid.NewString()+"/todos", genapi.CreateTodoRequest{Name: "x"}, nil).StatusCode)
	})

	t.Run("get", func(t *testing.T) {
		var got genapi.TodoResponse
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, base+"/"+todo.ID, nil, &got).StatusCode)
		assert.Equal(t, todo.ID, got.ID)
		assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, base+"/"+uuid.NewString(), nil, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound,
			c.do(http.MethodGet, "/todo-lists/"+uuid.NewString()+"/todos/"+todo.ID, nil, nil).StatusCode)
	})

	t.Run("a todo can't be reached through another list the user owns", func(t *testing.T) {
		other := createList(t, c, "Other")
		resp := c.do(http.MethodGet, "/todo-lists/"+other.ID+"/todos/"+todo.ID, nil, nil)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("update completes, keeps the completion time, and un-completes", func(t *testing.T) {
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

	t.Run("update requires completed and returns 404 for unknown todos", func(t *testing.T) {
		assert.Equal(t, http.StatusBadRequest, c.do(http.MethodPut, base+"/"+todo.ID, map[string]any{"name": "x"}, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound,
			c.do(http.MethodPut, base+"/"+uuid.NewString(), genapi.UpdateTodoRequest{Name: "x"}, nil).StatusCode)
	})

	t.Run("delete removes the row and its parent_list tuple", func(t *testing.T) {
		require.Equal(t, http.StatusNoContent, c.do(http.MethodDelete, base+"/"+todo.ID, nil, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, base+"/"+todo.ID, nil, nil).StatusCode)
		assert.Len(t, fgaTuples(t, "todo:"+todo.ID, "", ""), 1, "the parent_list link, until the job runs")
		assert.Equal(t, 1, jobCount(t, authorization.DeleteTuplesKind))
		runDueJobs(t)
		assert.Empty(t, fgaTuples(t, "todo:"+todo.ID, "", ""))
		assert.Equal(t, http.StatusNotFound, c.do(http.MethodDelete, base+"/"+todo.ID, nil, nil).StatusCode)
		assert.Zero(t, jobCount(t, authorization.DeleteTuplesKind))
	})
}

func TestCreateTodoInADeletedList(t *testing.T) {
	resetDB(t)
	c := newClient(t, defaultTestUser)
	list := createList(t, c, "Chores")
	require.Equal(t, http.StatusNoContent, c.do(http.MethodDelete, "/todo-lists/"+list.ID, nil, nil).StatusCode)

	// The list's tuples stay until the job runs, so the permission check passes and the insert finds no list.
	require.Equal(t, 1, jobCount(t, authorization.DeleteTuplesKind))
	resp := c.do(http.MethodPost, "/todo-lists/"+list.ID+"/todos", genapi.CreateTodoRequest{Name: "x"}, nil)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}

func TestListTodos(t *testing.T) {
	resetDB(t)
	userID := "todos-user-" + uuid.NewString()
	c := newClient(t, userID)

	var empty genapi.ListTodosResponse
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/todos", nil, &empty).StatusCode)
	assert.Empty(t, empty.Data)

	listA := createList(t, c, "A")
	listB := createList(t, c, "B")
	a1 := createTodo(t, c, listA.ID, "a1")
	createTodo(t, c, listA.ID, "a2")
	b1 := createTodo(t, c, listB.ID, "b1")
	c.do(http.MethodPut, "/todo-lists/"+listA.ID+"/todos/"+a1.ID, genapi.UpdateTodoRequest{Name: "a1", Completed: true}, nil)

	// Another user's todos never appear.
	other := newClient(t, "other-"+uuid.NewString())
	otherList := createList(t, other, "Theirs")
	createTodo(t, other, otherList.ID, "not mine")

	cases := []struct {
		query string
		want  int
	}{
		{"", 3},
		{"?completed=true", 1},
		{"?completed=false", 2},
	}
	for _, tc := range cases {
		var page genapi.ListTodosResponse
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/todos"+tc.query, nil, &page).StatusCode)
		assert.Len(t, page.Data, tc.want, tc.query)
		assert.Equal(t, int64(tc.want), page.Pagination.TotalRows, tc.query)
	}

	var paged genapi.ListTodosResponse
	c.do(http.MethodGet, "/todos?pageSize=1&page=2", nil, &paged)
	assert.Len(t, paged.Data, 1)
	assert.Equal(t, genapi.PaginationMetadata{Page: 2, PageSize: 1, TotalPages: 3, TotalRows: 3}, paged.Pagination)

	t.Run("in-list listing is isolated and filterable", func(t *testing.T) {
		var inB genapi.ListTodosResponse
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/todo-lists/"+listB.ID+"/todos", nil, &inB).StatusCode)
		require.Len(t, inB.Data, 1)
		assert.Equal(t, b1.ID, inB.Data[0].ID)

		var completedInA genapi.ListTodosResponse
		c.do(http.MethodGet, "/todo-lists/"+listA.ID+"/todos?completed=true", nil, &completedInA)
		require.Len(t, completedInA.Data, 1)
		assert.Equal(t, a1.ID, completedInA.Data[0].ID)

		assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, "/todo-lists/"+uuid.NewString()+"/todos", nil, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, "/todo-lists/"+otherList.ID+"/todos", nil, nil).StatusCode)
	})
}
