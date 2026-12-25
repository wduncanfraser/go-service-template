package app

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/core/api"
)

func TestPanicIsA500ThatIsAccessLoggedWithItsStack(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	errs := api.ErrorWriter{Logger: logger}
	h := edge(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }), logger, errs.WriteServerError)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))

	var requests, panics []map[string]any
	for line := range strings.Lines(buf.String()) {
		var entry map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		switch entry["msg"] {
		case "request":
			requests = append(requests, entry)
		case "panic in handler":
			panics = append(panics, entry)
		}
	}
	require.Len(t, requests, 1, "the panicked request has one access log line")
	assert.InDelta(t, http.StatusInternalServerError, requests[0]["status"], 0)
	require.Len(t, panics, 1)
	assert.Contains(t, panics[0]["stack"], "panic_test.go", "the panic is logged with its stack")
}
