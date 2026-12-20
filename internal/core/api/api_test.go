package api_test

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/core/api"
	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	"github.com/wduncanfraser/go-service-template/internal/core/validation"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
	"github.com/wduncanfraser/go-service-template/internal/platform/httpx"
)

func writeError(t *testing.T, err error) (*httptest.ResponseRecorder, genapi.ProblemDetails) {
	t.Helper()
	ew := api.ErrorWriter{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todo-lists/x", nil)
	httpx.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ew.WriteError(w, r, err)
	})).ServeHTTP(rec, req)
	var body genapi.ProblemDetails
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return rec, body
}

func TestWriteErrorRendersProblem(t *testing.T) {
	rec, body := writeError(t, api.NotFound(api.TodoListNotFoundMessage("abc")))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, api.ProblemContentType, rec.Header().Get("Content-Type"))
	assert.Equal(t, api.TypeNotFound, body.Type)
	assert.Equal(t, "Not Found", body.Title)
	assert.Equal(t, "Todo list not found: listId=abc", body.Detail)
	assert.Equal(t, "urn:request:"+rec.Header().Get(httpx.RequestIDHeader), body.Instance)
	assert.Nil(t, body.Errors)
}

func TestWriteErrorHidesUnexpectedErrors(t *testing.T) {
	rec, body := writeError(t, errors.New("database password is hunter2"))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, api.MessageServerError, body.Detail)
}

func TestWriteErrorFindsWrappedProblems(t *testing.T) {
	invalid := validation.Errors{{Path: "name", Message: "must have at least 1 characters"}}
	rec, body := writeError(t, errors.Join(errors.New("context"), api.ValidationFailed(invalid)))
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.NotNil(t, body.Errors)
	assert.Equal(t, map[string][]string{"name": {"must have at least 1 characters"}}, *body.Errors)
}

func TestForbiddenMessage(t *testing.T) {
	id := uuid.New()
	msg := api.ForbiddenMessage(&authorization.ForbiddenError{
		Resource: authorization.Todo{ID: id}, Permission: authorization.CanDelete,
	})
	assert.Equal(t, "Forbidden: missing 'can_delete' on todoId="+id.String(), msg)
}

func TestParseID(t *testing.T) {
	id := uuid.New()
	got, err := api.ParseID(id.String(), api.TodoNotFoundMessage)
	require.NoError(t, err)
	assert.Equal(t, id, got)

	_, err = api.ParseID("nope", api.TodoNotFoundMessage)
	var problem *api.Error
	require.ErrorAs(t, err, &problem)
	assert.Equal(t, http.StatusNotFound, problem.Status)
	assert.Equal(t, "Todo not found: todoId=nope", problem.Detail)
}

func TestPageParams(t *testing.T) {
	size, page, err := api.PageParams(nil, nil)
	require.NoError(t, err)
	assert.Equal(t, api.DefaultPageSize, size)
	assert.Equal(t, 1, page)

	for _, bad := range [][2]int{{0, 1}, {101, 1}, {10, 0}} {
		_, _, err := api.PageParams(&bad[0], &bad[1])
		assert.Error(t, err, bad)
	}
}
