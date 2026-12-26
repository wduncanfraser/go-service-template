//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apispec "github.com/wduncanfraser/go-service-template/api"
	"github.com/wduncanfraser/go-service-template/internal/app"
)

// specRouter finds a request's operation in the bundled spec, the one requests are checked against. Paths are
// matched without the server URL, as the app's request validator does. Objects are closed (see closeObjects).
var specRouter = sync.OnceValues(func() (routers.Router, error) {
	spec, err := openapi3.NewLoader().LoadFromData(apispec.TodoYAML)
	if err != nil {
		return nil, fmt.Errorf("load openapi spec: %w", err)
	}
	spec.Servers = nil
	closed := map[*openapi3.Schema]bool{}
	for _, schema := range spec.Components.Schemas {
		closeObjects(schema, closed)
	}
	for _, path := range spec.Paths.Map() {
		for _, op := range path.Operations() {
			for _, resp := range op.Responses.Map() {
				for _, media := range resp.Value.Content {
					closeObjects(media.Schema, closed)
				}
			}
		}
	}
	return gorillamux.NewRouter(spec)
})

// closeObjects disallows members an object schema doesn't list, unless it says otherwise, so a response with an
// undocumented member breaks the contract. The spec leaves additionalProperties unset, which allows them. The app's
// request validation keeps that default, so a request may carry members the service ignores.
func closeObjects(ref *openapi3.SchemaRef, closed map[*openapi3.Schema]bool) {
	if ref == nil || ref.Value == nil || closed[ref.Value] {
		return
	}
	schema := ref.Value
	closed[schema] = true
	if schema.Properties != nil && schema.AdditionalProperties.Has == nil && schema.AdditionalProperties.Schema == nil {
		disallowed := false
		schema.AdditionalProperties.Has = &disallowed
	}
	for _, property := range schema.Properties {
		closeObjects(property, closed)
	}
	closeObjects(schema.Items, closed)
}

// responseViolation checks the response to method path (a path with its query) against the bundled spec: the status,
// the content type, the body and the declared headers such as ETag. The generated handlers type only the success
// body, so this is what catches a wrong status, a missing ETag, an undocumented member, or a Problem built outside a
// handler that doesn't match the contract. It returns nil for a path outside /api/v1, which the spec doesn't describe,
// and for a request that matches no operation: routing answers those (404, 405), and the tests that send them assert
// the response themselves.
func responseViolation(method, path string, status int, header http.Header, body []byte) error {
	rest, ok := strings.CutPrefix(path, app.APIBasePath+"/")
	if !ok {
		return nil
	}
	router, err := specRouter()
	if err != nil {
		return err
	}
	u, err := url.Parse("/" + rest)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	req := &http.Request{Method: method, URL: u, Header: http.Header{}}
	route, params, err := router.FindRoute(req)
	if errors.Is(err, routers.ErrPathNotFound) || errors.Is(err, routers.ErrMethodNotAllowed) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find %s %s in the spec: %w", method, path, err)
	}
	options := &openapi3filter.Options{IncludeResponseStatus: true, MultiError: true}
	return openapi3filter.ValidateResponse(context.Background(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{
			Request: req, PathParams: params, Route: route, Options: options,
		},
		Status:  status,
		Header:  header,
		Body:    io.NopCloser(bytes.NewReader(body)),
		Options: options,
	})
}

// contractCheckingTransport fails a request, with an error naming each violation, when its response breaks the
// contract (see responseViolation). Every test client uses it; a test that has to receive an off-contract response
// needs a client without it.
type contractCheckingTransport struct{ base http.RoundTripper }

func (t contractCheckingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read the response: %w", err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if err := responseViolation(req.Method, req.URL.RequestURI(), resp.StatusCode, resp.Header, body); err != nil {
		return nil, fmt.Errorf("%s %s → %d breaks the contract: %w\nBody: %s",
			req.Method, req.URL.RequestURI(), resp.StatusCode, err, body)
	}
	return resp, nil
}

// TestResponseContract proves the response check runs: every other test passing under it would look the same if it
// silently checked nothing.
func TestResponseContract(t *testing.T) {
	// read creates a list and returns its path under /api/v1 and the body of a GET of it.
	read := func(t *testing.T) (string, map[string]any) {
		t.Helper()
		c := signedIn(t)
		list := createList(t, c, "List")
		path := "/todo-lists/" + list.ID
		var body map[string]any
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, path, nil, &body).StatusCode)
		return app.APIBasePath + path, body
	}
	check := func(t *testing.T, path string, status int, header http.Header, body any) error {
		t.Helper()
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		return responseViolation(http.MethodGet, path, status, header, raw)
	}
	okHeader := func() http.Header {
		return http.Header{"Content-Type": {"application/json"}, "Etag": {`"1"`}}
	}

	t.Run("every test client checks its responses", func(t *testing.T) {
		for _, c := range []*client{anonymousClient(t), newClient(t, defaultTestUser)} {
			assert.IsType(t, contractCheckingTransport{}, c.http.Transport)
		}
	})

	t.Run("a real response meets the contract", func(t *testing.T) {
		path, body := read(t)
		assert.NoError(t, check(t, path, http.StatusOK, okHeader(), body))
	})

	t.Run("a body without a required member breaks it", func(t *testing.T) {
		path, body := read(t)
		delete(body, "version")
		assert.ErrorContains(t, check(t, path, http.StatusOK, okHeader(), body), `"version"`)
	})

	t.Run("an undocumented member breaks it", func(t *testing.T) {
		path, body := read(t)
		body["owner"] = "a"
		assert.ErrorContains(t, check(t, path, http.StatusOK, okHeader(), body), `"owner"`)
	})

	t.Run("a 200 without its ETag breaks it", func(t *testing.T) {
		path, body := read(t)
		header := okHeader()
		header.Del("Etag")
		assert.ErrorContains(t, check(t, path, http.StatusOK, header, body), "ETag")
	})

	t.Run("an undocumented status breaks it", func(t *testing.T) {
		path, body := read(t)
		assert.Error(t, check(t, path, http.StatusTeapot, okHeader(), body))
	})

	t.Run("an error response that isn't a Problem breaks it", func(t *testing.T) {
		path, _ := read(t)
		notAProblem := map[string]any{"error": "gone"}
		problemJSON := http.Header{"Content-Type": {"application/problem+json"}}
		assert.Error(t, check(t, path, http.StatusNotFound, problemJSON, notAProblem), "the wrong body")
		assert.Error(t, check(t, path, http.StatusNotFound, http.Header{"Content-Type": {"application/json"}},
			notAProblem), "the wrong content type")
	})

	t.Run("a path the spec doesn't describe isn't checked", func(t *testing.T) {
		assert.NoError(t, check(t, "/health/live", http.StatusTeapot, http.Header{}, map[string]any{}))
		assert.NoError(t, check(t, app.APIBasePath+"/nowhere", http.StatusTeapot, http.Header{}, map[string]any{}))
	})
}
