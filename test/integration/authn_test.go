//go:build integration

package integration

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSessionNearExpiryIsRefreshed(t *testing.T) {
	refresh := goodRefreshToken
	value := sessionCookie(t, defaultTestUser, 2*time.Hour, &refresh)
	c := anonymousClient(t)
	c.cookie = testCookieName + "=" + value

	resp := c.do(http.MethodGet, "/todo-lists", nil, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var reissued *http.Cookie
	for _, cookie := range resp.Cookies() {
		if cookie.Name == testCookieName {
			reissued = cookie
		}
	}
	require.NotNil(t, reissued, "cookie re-issued with the new expiry")
	assert.Equal(t, value, reissued.Value, "same session id")
	assert.WithinDuration(t, time.Now().Add(7*24*time.Hour), reissued.Expires, time.Minute)
}

func TestFailedRefreshRequiresSigningInAgain(t *testing.T) {
	revoked := "revoked"
	for _, refresh := range []*string{&revoked, nil} {
		c := anonymousClient(t)
		c.cookie = testCookieName + "=" + sessionCookie(t, defaultTestUser, 2*time.Hour, refresh)

		resp := c.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusFound, resp.StatusCode)
		assert.Equal(t, "/login", resp.Header.Get("Location"))
	}
}

func TestSessionFarFromExpiryKeepsItsCookie(t *testing.T) {
	resp := newClient(t, defaultTestUser).do(http.MethodGet, "/todo-lists", nil, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, resp.Header.Values("Set-Cookie"))
}
