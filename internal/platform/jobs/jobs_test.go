package jobs

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func fixed(v float64) func() float64 { return func() float64 { return v } }

func TestBackoffDoublesPerAttemptWithJitter(t *testing.T) {
	assert.Equal(t, 2*time.Second, Backoff(1, fixed(1)))
	assert.Equal(t, time.Second, Backoff(1, fixed(0)))
	assert.Equal(t, 8*time.Second, Backoff(3, fixed(1)))
}

func TestBackoffIsAtMostAnHour(t *testing.T) {
	assert.Equal(t, time.Hour, Backoff(12, fixed(1)))
	assert.Equal(t, time.Hour, Backoff(100, fixed(1)))
	assert.Equal(t, 30*time.Minute, Backoff(100, fixed(0)))
}

func TestClaimWaitDoublesAfterEachFailedClaimUpToTheCap(t *testing.T) {
	poll := time.Second
	assert.Equal(t, poll, claimWait(poll, 0), "no failure: the poll interval")
	assert.Equal(t, poll, claimWait(poll, 1), "the first failure waits the poll interval")
	assert.Equal(t, 2*time.Second, claimWait(poll, 2))
	assert.Equal(t, 4*time.Second, claimWait(poll, 3))
	assert.Equal(t, 16*time.Second, claimWait(poll, 5))
	assert.Equal(t, maxClaimBackoff, claimWait(poll, 6), "capped")
	assert.Equal(t, maxClaimBackoff, claimWait(poll, 1000), "a long outage doesn't overflow")
	assert.Equal(t, time.Minute, claimWait(time.Minute, 3), "a poll interval above the cap is kept")
}
