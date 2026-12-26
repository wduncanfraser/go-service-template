//go:build integration

package integration

import (
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/core/api"
	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
)

// ifMatch is an If-Match request header.
func ifMatch(value string) http.Header { return http.Header{"If-Match": {value}} }

func updateList(c *client, id, name string, headers http.Header, out any) *http.Response {
	c.t.Helper()
	return c.doWith(http.MethodPut, "/todo-lists/"+id, headers, genapi.UpdateTodoListRequest{Name: name}, out)
}

func updateTodo(c *client, listID, id string, completed bool, headers http.Header, out any) *http.Response {
	c.t.Helper()
	body := genapi.UpdateTodoRequest{Name: "Todo", Completed: completed}
	return c.doWith(http.MethodPut, "/todo-lists/"+listID+"/todos/"+id, headers, body, out)
}

func getList(t *testing.T, c *client, id string) (genapi.TodoListResponse, *http.Response) {
	t.Helper()
	var list genapi.TodoListResponse
	resp := c.do(http.MethodGet, "/todo-lists/"+id, nil, &list)
	return list, resp
}

func assertPreconditionFailed(t *testing.T, resp *http.Response, problem genapi.ProblemDetails) {
	t.Helper()
	assert.Equal(t, http.StatusPreconditionFailed, resp.StatusCode)
	assert.Equal(t, api.TypePreconditionFailed, problem.Type)
	assert.Equal(t, "Precondition Failed", problem.Title)
	assert.Equal(t, api.MessagePreconditionFailed, problem.Detail)
	assert.Nil(t, problem.Errors)
}

func TestConditionalTodoListRequests(t *testing.T) {
	t.Run("a create, a read and each update carry the version and its ETag", func(t *testing.T) {
		c := signedIn(t)
		var list genapi.TodoListResponse
		created := c.do(http.MethodPost, "/todo-lists", genapi.CreateTodoListRequest{Name: "Original"}, &list)
		require.Equal(t, http.StatusCreated, created.StatusCode)
		assert.Equal(t, `"1"`, created.Header.Get("ETag"))
		assert.Equal(t, int64(1), list.Version)

		_, read := getList(t, c, list.ID)
		assert.Equal(t, `"1"`, read.Header.Get("ETag"))

		var updated genapi.TodoListResponse
		resp := updateList(c, list.ID, "Renamed", nil, &updated)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, `"2"`, resp.Header.Get("ETag"))
		assert.Equal(t, int64(2), updated.Version)
		_, read = getList(t, c, list.ID)
		assert.Equal(t, `"2"`, read.Header.Get("ETag"))
	})

	matching := []struct{ name, header string }{
		{"the current tag", `"1"`},
		{"*", "*"},
		{"a list including the current tag", `"7", "1"`},
	}
	for _, tc := range matching {
		header := tc.header
		t.Run("an update with If-Match of "+tc.name+" applies", func(t *testing.T) {
			c := signedIn(t)
			list := createList(t, c, "Original")
			var updated genapi.TodoListResponse
			resp := updateList(c, list.ID, "Renamed", ifMatch(header), &updated)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, "Renamed", updated.Name)
		})
	}

	notMatching := []struct{ name, header string }{
		{"another tag", `"2"`},
		{"a weak tag", `W/"1"`},
	}
	for _, tc := range notMatching {
		header := tc.header
		t.Run("an update with If-Match of "+tc.name+" is a 412 and changes nothing", func(t *testing.T) {
			c := signedIn(t)
			list := createList(t, c, "Original")
			var problem genapi.ProblemDetails
			assertPreconditionFailed(t, updateList(c, list.ID, "Renamed", ifMatch(header), &problem), problem)

			current, _ := getList(t, c, list.ID)
			assert.Equal(t, "Original", current.Name)
			assert.Equal(t, int64(1), current.Version)
		})
	}

	t.Run("an update with a stale ETag is a 412", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Original")
		require.Equal(t, http.StatusOK, updateList(c, list.ID, "First", ifMatch(`"1"`), nil).StatusCode)

		var problem genapi.ProblemDetails
		assertPreconditionFailed(t, updateList(c, list.ID, "Second", ifMatch(`"1"`), &problem), problem)
		current, _ := getList(t, c, list.ID)
		assert.Equal(t, "First", current.Name)
	})

	t.Run("a malformed If-Match is a 400 naming the header", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Original")
		var problem genapi.ProblemDetails
		resp := updateList(c, list.ID, "Renamed", ifMatch("1"), &problem)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		require.NotNil(t, problem.Errors)
		header := "If-Match"
		assert.Equal(t, []genapi.ErrorItem{{Header: &header, Code: "INVALID_FORMAT", Detail: "Has an invalid type or format."}},
			*problem.Errors)
	})

	t.Run("of two concurrent updates with the same ETag, one applies and the other is a 412", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Original")
		statuses := make([]int, 2)
		var wg sync.WaitGroup
		for i, name := range []string{"A", "B"} {
			wg.Go(func() { statuses[i] = updateList(c, list.ID, name, ifMatch(`"1"`), nil).StatusCode })
		}
		wg.Wait()

		assert.ElementsMatch(t, []int{http.StatusOK, http.StatusPreconditionFailed}, statuses)
		current, _ := getList(t, c, list.ID)
		assert.Equal(t, int64(2), current.Version)
	})

	t.Run("a delete with a stale ETag is a 412 and keeps the list; with the current one it deletes", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Original")
		require.Equal(t, http.StatusOK, updateList(c, list.ID, "Renamed", nil, nil).StatusCode)

		var problem genapi.ProblemDetails
		resp := c.doWith(http.MethodDelete, "/todo-lists/"+list.ID, ifMatch(`"1"`), nil, &problem)
		assertPreconditionFailed(t, resp, problem)
		_, read := getList(t, c, list.ID)
		assert.Equal(t, http.StatusOK, read.StatusCode)
		assert.Zero(t, jobCount(t, authorization.DeleteTuplesKind))

		resp = c.doWith(http.MethodDelete, "/todo-lists/"+list.ID, ifMatch(`"2"`), nil, nil)
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		_, read = getList(t, c, list.ID)
		assert.Equal(t, http.StatusNotFound, read.StatusCode)
	})

	t.Run("a delete with If-Match of a missing list is a 404", func(t *testing.T) {
		c := signedIn(t)
		resp := c.doWith(http.MethodDelete, "/todo-lists/"+uuid.NewString(), ifMatch("*"), nil, nil)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("a caller who can't write gets a 403 or 404, not a 412, whatever the If-Match", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "Original")
		other := newClient(t, secondTestUser)
		assert.Equal(t, http.StatusNotFound, updateList(other, list.ID, "Renamed", ifMatch(`"9"`), nil).StatusCode)

		grant(t, secondTestUser, "viewer", list.ID)
		assert.Equal(t, http.StatusForbidden, updateList(other, list.ID, "Renamed", ifMatch(`"9"`), nil).StatusCode)
		resp := other.doWith(http.MethodDelete, "/todo-lists/"+list.ID, ifMatch(`"9"`), nil, nil)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	})

	t.Run("an idempotent replay of a create carries the ETag of the stored body", func(t *testing.T) {
		c := signedIn(t)
		key := http.Header{idempotency.Header: {"key-1"}}
		var list genapi.TodoListResponse
		first := c.doWith(http.MethodPost, "/todo-lists", key, genapi.CreateTodoListRequest{Name: "Original"}, &list)
		require.Equal(t, http.StatusCreated, first.StatusCode)
		assert.Equal(t, `"1"`, first.Header.Get("ETag"))
		require.Equal(t, http.StatusOK, updateList(c, list.ID, "Renamed", nil, nil).StatusCode)

		replay := c.doWith(http.MethodPost, "/todo-lists", key, genapi.CreateTodoListRequest{Name: "Original"}, nil)
		assert.Equal(t, http.StatusCreated, replay.StatusCode)
		assert.Equal(t, `"1"`, replay.Header.Get("ETag"))
	})
}

func TestConditionalTodoRequests(t *testing.T) {
	t.Run("a create, a read and each update carry the version and its ETag; the list's is unchanged", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "List")
		var todo genapi.TodoResponse
		created := c.do(http.MethodPost, "/todo-lists/"+list.ID+"/todos", genapi.CreateTodoRequest{Name: "Todo"}, &todo)
		require.Equal(t, http.StatusCreated, created.StatusCode)
		assert.Equal(t, `"1"`, created.Header.Get("ETag"))
		assert.Equal(t, int64(1), todo.Version)
		read := c.do(http.MethodGet, "/todo-lists/"+list.ID+"/todos/"+todo.ID, nil, nil)
		assert.Equal(t, `"1"`, read.Header.Get("ETag"))

		var updated genapi.TodoResponse
		resp := updateTodo(c, list.ID, todo.ID, true, ifMatch(`"1"`), &updated)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, `"2"`, resp.Header.Get("ETag"))
		assert.Equal(t, int64(2), updated.Version)

		current, _ := getList(t, c, list.ID)
		assert.Equal(t, int64(1), current.Version)
	})

	t.Run("an update keeps an existing completion time, a domain rule", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "List")
		todo := createTodo(t, c, list.ID, "Todo")
		var completed genapi.TodoResponse
		require.Equal(t, http.StatusOK, updateTodo(c, list.ID, todo.ID, true, nil, &completed).StatusCode)

		var again genapi.TodoResponse
		resp := updateTodo(c, list.ID, todo.ID, true, ifMatch(`"2"`), &again)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.NotNil(t, completed.CompletedAt)
		require.NotNil(t, again.CompletedAt)
		assert.True(t, completed.CompletedAt.Equal(*again.CompletedAt))
		assert.Equal(t, int64(3), again.Version)
	})

	t.Run("an update with a stale ETag is a 412 and changes nothing", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "List")
		todo := createTodo(t, c, list.ID, "Todo")
		require.Equal(t, http.StatusOK, updateTodo(c, list.ID, todo.ID, true, nil, nil).StatusCode)

		var problem genapi.ProblemDetails
		assertPreconditionFailed(t, updateTodo(c, list.ID, todo.ID, false, ifMatch(`"1"`), &problem), problem)

		var current genapi.TodoResponse
		c.do(http.MethodGet, "/todo-lists/"+list.ID+"/todos/"+todo.ID, nil, &current)
		assert.True(t, current.Completed)
		assert.Equal(t, int64(2), current.Version)
	})

	t.Run("a delete with a stale ETag is a 412 and keeps the todo; with the current one it deletes", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "List")
		todo := createTodo(t, c, list.ID, "Todo")
		require.Equal(t, http.StatusOK, updateTodo(c, list.ID, todo.ID, true, nil, nil).StatusCode)
		path := "/todo-lists/" + list.ID + "/todos/" + todo.ID

		var problem genapi.ProblemDetails
		assertPreconditionFailed(t, c.doWith(http.MethodDelete, path, ifMatch(`"1"`), nil, &problem), problem)
		assert.Equal(t, http.StatusOK, c.do(http.MethodGet, path, nil, nil).StatusCode)

		assert.Equal(t, http.StatusNoContent, c.doWith(http.MethodDelete, path, ifMatch(`"2"`), nil, nil).StatusCode)
		assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, path, nil, nil).StatusCode)
	})

	t.Run("an idempotent replay of a create carries the ETag of the stored body", func(t *testing.T) {
		c := signedIn(t)
		list := createList(t, c, "List")
		key := http.Header{idempotency.Header: {"key-1"}}
		body := genapi.CreateTodoRequest{Name: "Todo"}
		first := c.doWith(http.MethodPost, "/todo-lists/"+list.ID+"/todos", key, body, nil)
		require.Equal(t, http.StatusCreated, first.StatusCode)

		replay := c.doWith(http.MethodPost, "/todo-lists/"+list.ID+"/todos", key, body, nil)
		assert.Equal(t, http.StatusCreated, replay.StatusCode)
		assert.Equal(t, `"1"`, replay.Header.Get("ETag"))
	})
}

func TestTodoListWrites(t *testing.T) {
	queries := db.New(env.app.Pool)
	// inserted empties the tables and inserts a list at version 1.
	inserted := func(t *testing.T) db.InsertTodoListParams {
		t.Helper()
		resetDB(t)
		insert := db.InsertTodoListParams{ID: uuid.New(), Name: "First", CreatedByUserID: "a"}
		_, err := queries.InsertTodoList(t.Context(), insert)
		require.NoError(t, err)
		return insert
	}

	t.Run("insert never overwrites: an existing id is a constraint violation", func(t *testing.T) {
		insert := inserted(t)

		again := insert
		again.Name, again.CreatedByUserID = "Second", "b"
		_, err := queries.InsertTodoList(t.Context(), again)
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		assert.Equal(t, "23505", pgErr.Code)
		row, err := queries.GetTodoList(t.Context(), insert.ID)
		require.NoError(t, err)
		assert.Equal(t, "First", row.Name)
	})

	t.Run("update increments the version, and is guarded by the version read", func(t *testing.T) {
		insert := inserted(t)
		row, err := queries.UpdateTodoList(t.Context(), db.UpdateTodoListParams{ID: insert.ID, Name: "Second", CreatedByUserID: "a", Version: 1})
		require.NoError(t, err)
		assert.Equal(t, int64(2), row.Version)

		_, err = queries.UpdateTodoList(t.Context(), db.UpdateTodoListParams{ID: insert.ID, Name: "Third", CreatedByUserID: "a", Version: 1})
		assert.True(t, errors.Is(err, pgx.ErrNoRows), "got %v", err)
		row, err = queries.GetTodoList(t.Context(), insert.ID)
		require.NoError(t, err)
		assert.Equal(t, "Second", row.Name)
	})
}
