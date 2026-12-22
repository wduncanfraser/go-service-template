//go:build integration

package integration

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/core/api"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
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
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}
}

func TestSessionFarFromExpiryKeepsItsCookie(t *testing.T) {
	resp := newClient(t, defaultTestUser).do(http.MethodGet, "/todo-lists", nil, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, resp.Header.Values("Set-Cookie"))
}

func TestUnauthenticatedAPICallsGet401(t *testing.T) {
	c := anonymousClient(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/todo-lists"},
		{http.MethodPatch, "/todo-lists"},
		{http.MethodGet, "/no-such-path"},
	} {
		resp := c.do(tc.method, tc.path, nil, nil)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s %s", tc.method, tc.path)
	}

	resp := c.raw(http.MethodGet, "/sessions")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "/sessions")
}

func TestWrongMethodIs405WithAllow(t *testing.T) {
	var problem genapi.ProblemDetails
	resp := newClient(t, defaultTestUser).do(http.MethodPatch, "/todo-lists/"+uuid.NewString(), nil, &problem)
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	assert.Equal(t, "GET, PUT, DELETE", resp.Header.Get("Allow"))
	assert.Equal(t, api.TypeBadRequest, problem.Type)
}

func TestCallback(t *testing.T) {
	const state = "test-state"
	callback := func(query string) *http.Response {
		c := anonymousClient(t)
		c.cookie = "oauth_state=" + state
		return c.raw(http.MethodGet, "/callback?"+query)
	}
	stateCleared := func(t *testing.T, resp *http.Response) {
		t.Helper()
		for _, cookie := range resp.Cookies() {
			if cookie.Name == "oauth_state" {
				assert.Equal(t, -1, cookie.MaxAge, "oauth_state cleared")
				return
			}
		}
		t.Error("oauth_state not cleared")
	}

	t.Run("signs in with a good code", func(t *testing.T) {
		resp := callback("state=" + state + "&code=" + goodAuthCode)
		assert.Equal(t, http.StatusFound, resp.StatusCode)
		var session *http.Cookie
		for _, cookie := range resp.Cookies() {
			if cookie.Name == testCookieName {
				session = cookie
			}
		}
		require.NotNil(t, session, "session cookie set")
		stateCleared(t, resp)
	})

	cases := []struct {
		name   string
		query  string
		status int
	}{
		{"rejects a mismatched state", "state=other&code=" + goodAuthCode, http.StatusUnauthorized},
		{"rejects a denied consent", "state=" + state + "&error=access_denied", http.StatusUnauthorized},
		{"rejects a code the provider refuses", "state=" + state + "&code=bad-code", http.StatusUnauthorized},
		{"returns 502 when the token endpoint fails", "state=" + state + "&code=" + tokenOutageCode, http.StatusBadGateway},
		{"returns 502 when the identity endpoint fails", "state=" + state + "&code=" + identityOutageCode, http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := callback(tc.query)
			assert.Equal(t, tc.status, resp.StatusCode)
			assert.Equal(t, api.ProblemContentType, resp.Header.Get("Content-Type"))
			stateCleared(t, resp)
		})
	}
}
