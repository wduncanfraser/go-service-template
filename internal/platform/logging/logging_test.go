package logging_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"github.com/wduncanfraser/go-service-template/internal/platform/httpx"
	"github.com/wduncanfraser/go-service-template/internal/platform/logging"
)

// lines decodes buf's JSON log lines.
func lines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	dec := json.NewDecoder(buf)
	for dec.More() {
		var line map[string]any
		require.NoError(t, dec.Decode(&line))
		out = append(out, line)
	}
	return out
}

func TestNew(t *testing.T) {
	t.Run("adds the request id and the active trace and span ids", func(t *testing.T) {
		var buf bytes.Buffer
		logger := logging.New(&buf, slog.LevelInfo)
		sc := trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled,
		})
		handler := httpx.RequestID(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			ctx := trace.ContextWithSpanContext(r.Context(), sc)
			logger.With("component", "test").InfoContext(ctx, "handled", "k", "v")
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set(httpx.RequestIDHeader, "req-123")
		handler.ServeHTTP(httptest.NewRecorder(), req)

		got := lines(t, &buf)
		require.Len(t, got, 1)
		assert.Equal(t, "handled", got[0]["msg"])
		assert.Equal(t, "test", got[0]["component"], "attributes from With are kept")
		assert.Equal(t, "v", got[0]["k"])
		assert.Equal(t, "req-123", got[0]["request_id"])
		assert.Equal(t, sc.TraceID().String(), got[0]["trace_id"])
		assert.Equal(t, sc.SpanID().String(), got[0]["span_id"])
	})

	t.Run("adds nothing outside a request or a span", func(t *testing.T) {
		var buf bytes.Buffer
		logging.New(&buf, slog.LevelInfo).InfoContext(context.Background(), "started")
		got := lines(t, &buf)
		require.Len(t, got, 1)
		for _, key := range []string{"request_id", "trace_id", "span_id"} {
			assert.NotContains(t, got[0], key)
		}
	})

	levels := []struct {
		name, level string
		logged      []string
	}{
		{"debug logs everything", "debug", []string{"DEBUG", "INFO", "WARN", "ERROR"}},
		{"the level is case-insensitive", "Warn", []string{"WARN", "ERROR"}},
		{"an unknown level means info", "verbose", []string{"INFO", "WARN", "ERROR"}},
	}
	for _, tc := range levels {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := logging.New(&buf, logging.NewLevel(tc.level))
			ctx := context.Background()
			for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
				logger.Log(ctx, level, "message")
			}
			var logged []string
			for _, line := range lines(t, &buf) {
				logged = append(logged, line["level"].(string))
			}
			assert.Equal(t, tc.logged, logged)
		})
	}
}

func TestNewLevel(t *testing.T) {
	t.Run("changing it changes what's logged", func(t *testing.T) {
		var buf bytes.Buffer
		level := logging.NewLevel("info")
		logger := logging.New(&buf, level)
		logger.Debug("hidden")
		level.Set(slog.LevelDebug)
		logger.Debug("shown")
		got := lines(t, &buf)
		require.Len(t, got, 1)
		assert.Equal(t, "shown", got[0]["msg"])
	})
}

func TestLevelHandler(t *testing.T) {
	// serve sends method with body to a handler for level, and returns the response and what it logged.
	serve := func(t *testing.T, level *slog.LevelVar, method, body string) (*httptest.ResponseRecorder, []map[string]any) {
		t.Helper()
		var buf bytes.Buffer
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/logging", strings.NewReader(body))
		logging.LevelHandler(level, logging.New(&buf, level)).ServeHTTP(rec, req)
		return rec, lines(t, &buf)
	}
	decode := func(t *testing.T, rec *httptest.ResponseRecorder) string {
		t.Helper()
		var body struct{ Level string }
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
		return body.Level
	}

	t.Run("GET answers the current level", func(t *testing.T) {
		rec, _ := serve(t, logging.NewLevel("warn"), http.MethodGet, "")
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		assert.Equal(t, "WARN", decode(t, rec))
	})

	t.Run("PUT changes it, in any case, and logs the change", func(t *testing.T) {
		level := logging.NewLevel("info")
		rec, logged := serve(t, level, http.MethodPut, `{"level":"debug"}`)
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, "DEBUG", decode(t, rec))
		assert.Equal(t, slog.LevelDebug, level.Level())
		require.Len(t, logged, 1)
		assert.Equal(t, "WARN", logged[0]["level"])
		assert.Equal(t, "log level changed", logged[0]["msg"])
		assert.Equal(t, "INFO", logged[0]["from"])
		assert.Equal(t, "DEBUG", logged[0]["to"])
	})

	for name, tc := range map[string]struct{ from, to string }{
		"down to ERROR": {"info", "error"},
		"up from ERROR": {"error", "debug"},
	} {
		t.Run("a change "+name+" is still logged", func(t *testing.T) {
			_, logged := serve(t, logging.NewLevel(tc.from), http.MethodPut, `{"level":"`+tc.to+`"}`)
			require.Len(t, logged, 1)
			assert.Equal(t, "log level changed", logged[0]["msg"])
		})
	}

	for name, body := range map[string]string{
		"an unknown level":       `{"level":"verbose"}`,
		"a body that isn't JSON": `debug`,
	} {
		t.Run(name+" is a 400 and changes nothing", func(t *testing.T) {
			level := logging.NewLevel("info")
			rec, logged := serve(t, level, http.MethodPut, body)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Equal(t, slog.LevelInfo, level.Level())
			assert.Empty(t, logged)
		})
	}
}
