package logging_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
		logger := logging.New(&buf, "info")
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
		logging.New(&buf, "info").InfoContext(context.Background(), "started")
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
			logger := logging.New(&buf, tc.level)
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
