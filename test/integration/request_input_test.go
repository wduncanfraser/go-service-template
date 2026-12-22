//go:build integration

package integration

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/core/api"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
)

func TestOnlyCanonicalPathIDs(t *testing.T) {
	c := newClient(t, defaultTestUser)
	list := createList(t, c, "ids")
	hex := strings.ReplaceAll(list.ID, "-", "")

	assert.Equal(t, http.StatusOK, c.do(http.MethodGet, "/todo-lists/"+strings.ToUpper(list.ID), nil, nil).StatusCode,
		"case doesn't matter")
	for name, id := range map[string]string{
		"no hyphens": hex,
		"braces":     "{" + list.ID + "}",
		"urn":        "urn:uuid:" + list.ID,
	} {
		t.Run(name, func(t *testing.T) {
			var problem genapi.ProblemDetails
			resp := c.do(http.MethodGet, "/todo-lists/"+id, nil, &problem)
			assert.Equal(t, http.StatusNotFound, resp.StatusCode)
			assert.Equal(t, api.TypeNotFound, problem.Type)
		})
	}
}

func TestUnsetDescriptionIsOmitted(t *testing.T) {
	c := newClient(t, defaultTestUser)
	list := createList(t, c, "no description")

	var raw map[string]any
	resp := c.do(http.MethodGet, "/todo-lists/"+list.ID, nil, &raw)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.NotContains(t, raw, "description")
}

func TestBodyContentType(t *testing.T) {
	c := newClient(t, defaultTestUser)
	for name, contentType := range map[string]string{"text/plain": "text/plain", "none": ""} {
		t.Run(name, func(t *testing.T) {
			resp := c.createListRaw(contentType, strings.NewReader(`{"name":"x"}`))
			assertProblem(t, resp, http.StatusUnsupportedMediaType, api.TypeBadRequest, api.MessageUnsupportedMediaType)
		})
	}
}

func TestBodyLimit(t *testing.T) {
	c := newClient(t, defaultTestUser)
	overLimit := `{"name":"` + strings.Repeat("a", testMaxBodyBytes) + `"}`

	t.Run("declared length", func(t *testing.T) {
		resp := c.createListRaw("application/json", strings.NewReader(overLimit))
		assertProblem(t, resp, http.StatusRequestEntityTooLarge, api.TypeBadRequest, api.MessageBodyTooLarge)
	})

	t.Run("chunked", func(t *testing.T) {
		// A reader of unknown length makes the client send the body chunked, without a Content-Length.
		body := io.MultiReader(strings.NewReader(overLimit))
		resp := c.createListRaw("application/json", body)
		assertProblem(t, resp, http.StatusRequestEntityTooLarge, api.TypeBadRequest, api.MessageBodyTooLarge)
	})

	t.Run("at the limit reaches validation", func(t *testing.T) {
		atLimit := `{"name":"` + strings.Repeat("a", testMaxBodyBytes-len(`{"name":""}`)) + `"}`
		resp := c.createListRaw("application/json", strings.NewReader(atLimit))
		assert.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode, "the name is too long, but the body is read")
	})
}

func assertProblem(t *testing.T, resp *http.Response, status int, problemType, detail string) {
	t.Helper()
	require.Equal(t, status, resp.StatusCode)
	assert.Equal(t, api.ProblemContentType, resp.Header.Get("Content-Type"))
	var problem genapi.ProblemDetails
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&problem))
	assert.Equal(t, problemType, problem.Type)
	assert.Equal(t, detail, problem.Detail)
}
