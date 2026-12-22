package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/wduncanfraser/go-service-template/internal/platform/httpx"
)

func TestRequestID(t *testing.T) {
	var seen string
	h := httpx.RequestID(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = httpx.RequestIDFromContext(r.Context())
	}))

	serve := func(incoming string) string {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if incoming != "" {
			req.Header.Set(httpx.RequestIDHeader, incoming)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assert.Equal(t, seen, rec.Header().Get(httpx.RequestIDHeader))
		return seen
	}

	assert.Equal(t, "abc-123", serve("abc-123"), "well-formed ids are reused")
	assert.Len(t, serve(""), 32, "missing ids are generated")
	generated := serve("bad id\nwith newline")
	assert.False(t, strings.Contains(generated, "\n"), "malformed ids are replaced")
	assert.Equal(t, "A.b_c+d/e=", serve("A.b_c+d/e="), "base64 and mixed-case ids are reused")
	assert.Equal(t, strings.Repeat("a", 128), serve(strings.Repeat("a", 128)), "128 characters are reused")
	assert.Len(t, serve(strings.Repeat("a", 129)), 32, "overlong ids are replaced")
}
