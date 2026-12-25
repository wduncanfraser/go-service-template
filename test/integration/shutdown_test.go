//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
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
	a.Jobs = newWorker(t, 1, handler)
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
