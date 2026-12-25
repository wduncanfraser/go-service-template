//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

var blockingKind = jobs.Kind{Name: "test.blocking", Timeout: time.Minute}

// blocking runs until its context ends, and reports that it started and that it was cancelled.
type blocking struct{ started, cancelled chan struct{} }

func (blocking) Kind() jobs.Kind         { return blockingKind }
func (blocking) Interval() time.Duration { return 0 }

func (b blocking) Handle(ctx context.Context, _ json.RawMessage) error {
	close(b.started)
	<-ctx.Done()
	close(b.cancelled)
	return ctx.Err()
}

func TestShutdownCancelsJobsStillRunningAtItsDeadline(t *testing.T) {
	resetDB(t)
	cfg := env.cfg
	cfg.Server.Port = 0
	cfg.Server.ShutdownTimeout = 300 * time.Millisecond
	a, err := newAppWith(t.Context(), cfg, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	handler := blocking{started: make(chan struct{}), cancelled: make(chan struct{})}
	tel, err := telemetry.NewForTest(nil)
	require.NoError(t, err)
	a.Jobs, err = jobs.NewWorker(env.app.Pool, config.Jobs{Workers: 1, Retention: time.Hour, PollInterval: time.Second},
		tel, slog.New(slog.NewTextHandler(io.Discard, nil)), handler)
	require.NoError(t, err)
	enqueue(t, blockingKind, 0, 0)

	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	select {
	case <-handler.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the job never started")
	}

	stop()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't return after the shutdown timeout")
	}
	select {
	case <-handler.cancelled:
	case <-time.After(time.Second):
		t.Fatal("the job still running at the deadline wasn't cancelled")
	}

	// Stopped, not failed: it's left leased for another worker to reclaim, and no run is counted.
	var attempts int
	var lastError *string
	var leased bool
	require.NoError(t, env.app.Pool.QueryRow(context.Background(),
		"SELECT attempts, last_error, locked_until > now() FROM job").Scan(&attempts, &lastError, &leased))
	assert.Equal(t, 1, attempts)
	assert.Nil(t, lastError)
	assert.True(t, leased)
	recorder := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	assert.NotContains(t, recorder.Body.String(), "jobs_runs_total{")
}

func TestCloseDoesNotWaitForeverForAHeldConnection(t *testing.T) {
	a, err := newApp(t.Context(), nil)
	require.NoError(t, err)
	conn, err := a.Pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Close(ctx) }()
	select {
	case err := <-done:
		assert.ErrorContains(t, err, "database pool didn't close in time")
	case <-time.After(3 * time.Second):
		t.Fatal("Close waited for the held connection")
	}
}
