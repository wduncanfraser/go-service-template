package authn

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/platform/redisclient"
)

// An unreachable Valkey holds a store call for storeTimeout, not for every retry of a connect that times out.
func TestStoreCallsGiveUpAfterStoreTimeout(t *testing.T) {
	options := redisclient.Options("valkey.invalid:6379", "")
	// Like a host that drops packets: each connect waits out its DialTimeout.
	options.Dialer = func(ctx context.Context, network, _ string) (net.Conn, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(options.DialTimeout):
			return nil, &net.OpError{Op: "dial", Net: network, Err: os.ErrDeadlineExceeded}
		}
	}
	client := redis.NewClient(options)
	t.Cleanup(func() { _ = client.Close() })

	start := time.Now()
	_, err := NewSessionStore(client).Read(context.Background(), "session-id")
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.InDelta(t, storeTimeout.Seconds(), elapsed.Seconds(), 0.5)
}
