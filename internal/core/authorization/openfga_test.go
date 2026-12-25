package authorization_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
)

// A failed OpenFGA call isn't retried: the call's one timeout bounds it, and a job retries through the queue.
func TestOpenFGACallsAreNotRetried(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	service, err := authorization.NewOpenFGAService(
		config.OpenFGA{APIURL: server.URL, StoreName: "todo"}, server.Client(), noop.NewTracerProvider().Tracer("test"),
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	require.NoError(t, err)

	require.Error(t, service.Ping(context.Background()))
	assert.Equal(t, int32(1), requests.Load())
}
