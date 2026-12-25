package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// A request stopped because its client went away is a 499, logged at Debug: it isn't a server error.
func TestWriteErrorForAClientThatWentAway(t *testing.T) {
	var logs bytes.Buffer
	ew := api.ErrorWriter{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()

	ew.WriteError(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil),
		fmt.Errorf("query failed: %w", context.Canceled))

	assert.Equal(t, api.StatusClientClosedRequest, rec.Code)
	assert.Empty(t, rec.Body.String())
	assert.Empty(t, logs.String(), "nothing logged at Info or above")
}

func TestWriteErrorFindsWrappedProblems(t *testing.T) {
	invalid := validation.Errors{{
		Path: "name", Failure: validation.Failure{Code: validation.CodeInvalidSize, Message: "Must have at least 1 character."},
	}}
	rec, body := writeError(t, errors.Join(errors.New("context"), api.ValidationFailed(invalid)))
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.NotNil(t, body.Errors)
	pointer := "/name"
	want := genapi.ErrorItem{Pointer: &pointer, Code: "INVALID_SIZE", Detail: "Must have at least 1 character."}
	assert.Equal(t, []genapi.ErrorItem{want}, *body.Errors)
}

func TestWriteBadRequestNamesTheParameter(t *testing.T) {
	ew := api.ErrorWriter{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for err, want := range map[error]genapi.ErrorItem{
		&genapi.InvalidParamFormatError{ParamName: "pageSize", Err: errors.New("strconv: abc")}: api.ParameterError(
			"pageSize", validation.CodeInvalidFormat,
		),
		&genapi.RequiredParamError{ParamName: "list-id"}: api.ParameterError("list-id", validation.CodeFieldRequired),
		errors.New("json: unexpected end of JSON input"): api.BodyError("", validation.CodeRequestDeserializationError),
	} {
		rec := httptest.NewRecorder()
		ew.WriteBadRequest(rec, httptest.NewRequest(http.MethodGet, "/", nil), err)
		var body genapi.ProblemDetails
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Equal(t, api.MessageContractViolation, body.Detail, "the library's message stays out of the response")
		require.NotNil(t, body.Errors)
		assert.Equal(t, []genapi.ErrorItem{want}, *body.Errors)
	}
}

func TestJSONPointer(t *testing.T) {
	assert.Empty(t, api.JSONPointer())
	assert.Equal(t, "/name", api.JSONPointer("name"))
	assert.Equal(t, "/items/0/a~1b~0c", api.JSONPointer("items", "0", "a/b~c"))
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
	assert.Equal(t, int64(1), page)

	for _, bad := range []struct {
		size int
		page int64
	}{{0, 1}, {101, 1}, {10, 0}} {
		_, _, err := api.PageParams(&bad.size, &bad.page)
		assert.Error(t, err, bad)
	}
}

func TestETag(t *testing.T) {
	t.Parallel()
	assert.Equal(t, `"3"`, api.ETag(3))
}

func TestParseIfMatch(t *testing.T) {
	t.Parallel()
	header := func(s string) *string { return &s }
	cases := []struct {
		name   string
		header *string
		met    []int64
		unmet  []int64
	}{
		{"no header is no precondition", nil, []int64{1, 42}, nil},
		{"* is any version", header("*"), []int64{1, 42}, nil},
		{"a list of tags, whatever the spacing", header(` "1" ,"3",  "7"`), []int64{1, 3, 7}, []int64{2}},
		{"comparison is strong, so a weak tag never matches", header(`W/"3", "4"`), []int64{4}, []int64{3}},
		{"comparison is of the whole tag", header(`"01", "+1", "-0"`), nil, []int64{0, 1}},
		{"a tag that isn't a version never matches", header(`"abc"`), nil, []int64{1}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			precondition := api.ParseIfMatch(c.header)
			for _, version := range c.met {
				assert.NoError(t, precondition.Check(version), "version %d", version)
			}
			for _, version := range c.unmet {
				assert.Error(t, precondition.Check(version), "version %d", version)
			}
		})
	}
}
