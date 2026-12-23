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
