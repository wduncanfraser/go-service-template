package authn

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestSigner(t *testing.T) {
	s := NewSigner([]byte("key"))
	value := s.Sign("session-id")

	id, ok := s.Verify(value)
	assert.True(t, ok)
	assert.Equal(t, "session-id", id)

	for _, forged := range []string{
		"session-id",                // unsigned
		"other-id" + value[10:],     // id swapped, signature kept
		value[:len(value)-2] + "00", // signature tampered
		"/" + value[11:],            // empty id
		"session-id/not-hex",
	} {
		_, ok := s.Verify(forged)
		assert.False(t, ok, forged)
	}

	_, ok = NewSigner([]byte("other key")).Verify(value)
	assert.False(t, ok, "signature from another key")
}

func TestExpiredOrExpiringSoon(t *testing.T) {
	now := time.Now()
	assert.False(t, UserSession{Expiration: now.Add(48 * time.Hour)}.ExpiredOrExpiringSoon(now))
	assert.True(t, UserSession{Expiration: now.Add(23 * time.Hour)}.ExpiredOrExpiringSoon(now))
	assert.True(t, UserSession{Expiration: now.Add(-time.Hour)}.ExpiredOrExpiringSoon(now))
}

func TestNewSessionIDIsUnique(t *testing.T) {
	assert.NotEqual(t, newSessionID(), newSessionID())
	assert.Len(t, newSessionID(), 2*sessionIDBytes)
}
