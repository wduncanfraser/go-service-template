//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/app"
	"github.com/wduncanfraser/go-service-template/internal/authn"
	"github.com/wduncanfraser/go-service-template/internal/core/api"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
)

// TestSessionRefresh covers renewing a session's Discord tokens as it nears expiry.
func TestSessionRefresh(t *testing.T) {
	t.Run("a session near expiry is refreshed", func(t *testing.T) {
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
	})

	t.Run("a session far from expiry keeps its cookie", func(t *testing.T) {
		resp := newClient(t, defaultTestUser).do(http.MethodGet, "/todo-lists", nil, nil)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Empty(t, resp.Header.Values("Set-Cookie"))
	})

	t.Run("a failed refresh requires signing in again", func(t *testing.T) {
		revoked := "revoked"
		c := anonymousClient(t)
		c.cookie = testCookieName + "=" + sessionCookie(t, defaultTestUser, 2*time.Hour, &revoked)

		resp := c.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})

	t.Run("a session without a refresh token is used until it expires", func(t *testing.T) {
		c := anonymousClient(t)
		c.cookie = testCookieName + "=" + sessionCookie(t, defaultTestUser, 2*time.Hour, nil)

		resp := c.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "it can't be refreshed, but it hasn't expired")
		assert.Empty(t, resp.Header.Values("Set-Cookie"), "not refreshed, so no new cookie")
	})

	t.Run("a refresh without an expiry keeps the session", func(t *testing.T) {
		refresh := noExpiryRefreshToken
		value := sessionCookie(t, defaultTestUser, 2*time.Hour, &refresh)
		c := anonymousClient(t)
		c.cookie = testCookieName + "=" + value

		resp := c.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "treated as an outage: the current session is still used")
		assert.Empty(t, resp.Header.Values("Set-Cookie"), "not refreshed, so no new cookie")
	})

	t.Run("a refused refresh uses a session another request refreshed", func(t *testing.T) {
		refresh := "raced-refresh-token"
		value := sessionCookie(t, defaultTestUser, 2*time.Hour, &refresh)
		key, err := env.cfg.Authentication.SigningKey()
		require.NoError(t, err)
		id, ok := authn.NewSigner(key).Verify(value)
		require.True(t, ok)

		// Another request refreshes the session first, so the provider refuses this one's now-used token.
		rotated := "rotated-refresh-token"
		winner := authn.UserSession{
			UserID: defaultTestUser, AccessToken: "winner-access-token", RefreshToken: &rotated,
			Expiration: time.Now().Add(7 * 24 * time.Hour),
		}
		store := authn.NewSessionStore(env.app.Redis)
		beforeRefusingRefresh.Store(refresh, func() { _ = store.Write(context.Background(), id, winner) })
		t.Cleanup(func() { beforeRefusingRefresh.Delete(refresh) })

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
		require.NotNil(t, reissued, "cookie re-issued with the winner's expiry")
		assert.WithinDuration(t, winner.Expiration, reissued.Expires, time.Second)

		stored, err := store.Read(t.Context(), id)
		require.NoError(t, err)
		assert.Equal(t, "winner-access-token", stored.AccessToken, "the winner's session is kept, not overwritten")
	})

	t.Run("a refresh finishing after another uses that session", func(t *testing.T) {
		other := "other-refresh-token"
		winner := authn.UserSession{
			UserID: defaultTestUser, AccessToken: "other-access-token", RefreshToken: &other,
			Expiration: time.Now().Add(7 * 24 * time.Hour),
		}
		id, value := slowRefreshSession(t, func(store *authn.SessionStore, id string) {
			_ = store.Write(context.Background(), id, winner)
		})
		c := anonymousClient(t)
		c.cookie = testCookieName + "=" + value

		resp := c.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		stored, err := authn.NewSessionStore(env.app.Redis).Read(t.Context(), id)
		require.NoError(t, err)
		assert.Equal(t, "other-access-token", stored.AccessToken, "the other request's session is kept")
	})

	t.Run("a refresh that can't reach Discord keeps the session", func(t *testing.T) {
		refresh := refreshOutageToken
		c := anonymousClient(t)
		c.cookie = testCookieName + "=" + sessionCookie(t, defaultTestUser, 2*time.Hour, &refresh)

		resp := c.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "the session hasn't expired, so it's still used")
		assert.Empty(t, resp.Header.Values("Set-Cookie"), "not refreshed, so no new cookie")
	})

	t.Run("a rate-limited refresh keeps the session", func(t *testing.T) {
		refresh := rateLimitedRefreshToken
		c := anonymousClient(t)
		c.cookie = testCookieName + "=" + sessionCookie(t, defaultTestUser, 2*time.Hour, &refresh)

		resp := c.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "a 429 means Discord is unavailable, not that it refused the token")
		assert.Empty(t, resp.Header.Values("Set-Cookie"), "not refreshed, so no new cookie")
	})

	// A refresh that has started finishes when the client gives up: Discord may already have replaced the refresh
	// token, so the stored session must get the new one.
	t.Run("a refresh finishes when the client gives up", func(t *testing.T) {
		refresh := slowRefreshToken
		value := sessionCookie(t, defaultTestUser, 2*time.Hour, &refresh)
		key, err := env.cfg.Authentication.SigningKey()
		require.NoError(t, err)
		id, ok := authn.NewSigner(key).Verify(value)
		require.True(t, ok)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// The client gives up while Discord is answering; the pause lets the server see the closed connection.
		beforeAnsweringRefresh.Store(slowRefreshToken, func() { cancel(); time.Sleep(200 * time.Millisecond) })
		t.Cleanup(func() { beforeAnsweringRefresh.Delete(slowRefreshToken) })

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.server.URL+app.APIBasePath+"/todo-lists", nil)
		require.NoError(t, err)
		req.Header.Set("Cookie", testCookieName+"="+value)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		require.ErrorIs(t, err, context.Canceled)

		store := authn.NewSessionStore(env.app.Redis)
		assert.EventuallyWithT(t, func(c *assert.CollectT) {
			session, err := store.Read(context.Background(), id)
			require.NoError(c, err)
			assert.Equal(c, "refreshed-access-token", session.AccessToken)
			require.NotNil(c, session.RefreshToken)
			assert.Equal(c, "next-refresh-token", *session.RefreshToken)
		}, 5*time.Second, 50*time.Millisecond)
	})
}

// TestSessions covers GET /sessions and the per-user session index.
func TestSessions(t *testing.T) {
	t.Run("lists the user's sessions without their tokens", func(t *testing.T) {
		alice := "alice-" + uuid.NewString()
		c := newClient(t, alice)
		newClient(t, alice)
		newClient(t, "bob-"+uuid.NewString())

		resp := c.get("/sessions")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var sessions []map[string]any
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&sessions))
		require.Len(t, sessions, 2)
		for _, session := range sessions {
			keys := make([]string, 0, len(session))
			for key := range session {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			assert.Equal(t, []string{"expiration", "userId"}, keys)
			assert.Equal(t, alice, session["userId"])
		}
	})

	t.Run("the index expires with the user's last session", func(t *testing.T) {
		ctx := t.Context()
		user := "index-user-" + uuid.NewString()
		index := "user:" + user + ":sessions"
		store := authn.NewSessionStore(env.app.Redis)
		write := func(id string, ttl time.Duration) time.Time {
			expiration := time.Now().Add(ttl)
			require.NoError(t, store.Write(ctx, id, authn.UserSession{UserID: user, Expiration: expiration}))
			return expiration
		}
		indexExpiry := func() time.Time {
			ms, err := env.app.Redis.PExpireTime(ctx, index).Result()
			require.NoError(t, err)
			require.Positive(t, ms, "the index has an expiry")
			return time.UnixMilli(int64(ms / time.Millisecond))
		}

		first := write("first", time.Hour)
		assert.WithinDuration(t, first, indexExpiry(), time.Millisecond)

		later := write("later", 2*time.Hour)
		assert.WithinDuration(t, later, indexExpiry(), time.Millisecond, "a later session extends it")

		write("earlier", 30*time.Minute)
		assert.WithinDuration(t, later, indexExpiry(), time.Millisecond, "an earlier one doesn't shorten it")

		// An expired entry, as left by a session that ended without signing out, is removed by the next write.
		require.NoError(t, env.app.Redis.ZAdd(ctx, index, redis.Z{
			Score: float64(time.Now().Add(-time.Minute).UnixMilli()), Member: "expired",
		}).Err())
		write("next", time.Hour)
		members, err := env.app.Redis.ZRange(ctx, index, 0, -1).Result()
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"first", "later", "earlier", "next"}, members)
	})
}

// TestAPIRouting covers requests the API answers before any handler runs.
func TestAPIRouting(t *testing.T) {
	t.Run("a call without a session is a 401", func(t *testing.T) {
		c := anonymousClient(t)
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/todo-lists"},
			{http.MethodPatch, "/todo-lists"},
			{http.MethodGet, "/no-such-path"},
		} {
			resp := c.do(tc.method, tc.path, nil, nil)
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s %s", tc.method, tc.path)
		}

		resp := c.get("/sessions")
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "/sessions")
	})

	t.Run("a wrong method is a 405 with Allow", func(t *testing.T) {
		var problem genapi.ProblemDetails
		resp := newClient(t, defaultTestUser).do(http.MethodPatch, "/todo-lists/"+uuid.NewString(), nil, &problem)
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
		assert.Equal(t, "GET, PUT, DELETE", resp.Header.Get("Allow"))
		assert.Equal(t, api.TypeBadRequest, problem.Type)
	})

	t.Run("a trailing slash is a 404", func(t *testing.T) {
		c := newClient(t, defaultTestUser)
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/todo-lists/"},
			{http.MethodDelete, "/todo-lists/" + uuid.NewString() + "/"},
		} {
			var problem genapi.ProblemDetails
			resp := c.do(tc.method, tc.path, nil, &problem)
			assert.Equal(t, http.StatusNotFound, resp.StatusCode, "%s %s", tc.method, tc.path)
			assert.Empty(t, resp.Header.Get("Allow"), "%s %s", tc.method, tc.path)
			assert.Equal(t, api.TypeNotFound, problem.Type, "%s %s", tc.method, tc.path)
		}
	})
}

func TestCallback(t *testing.T) {
	const state = "test-state"
	callback := func(query string) *http.Response {
		c := anonymousClient(t)
		c.cookie = "oauth_state=" + state
		return c.get("/callback?" + query)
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
		{"returns 502 when the token endpoint rate-limits", "state=" + state + "&code=" + rateLimitedCode, http.StatusBadGateway},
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

// TestSignIn covers /login and the parts of /callback outside TestCallback's cases.
func TestSignIn(t *testing.T) {
	t.Run("login binds a state to the browser", func(t *testing.T) {
		resp := anonymousClient(t).get("/login")
		require.Equal(t, http.StatusFound, resp.StatusCode)
		location, err := url.Parse(resp.Header.Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, env.discord.URL+"/authorize", location.Scheme+"://"+location.Host+location.Path)

		var state *http.Cookie
		for _, cookie := range resp.Cookies() {
			if cookie.Name == "oauth_state" {
				state = cookie
			}
		}
		require.NotNil(t, state, "state cookie set")
		assert.Len(t, state.Value, 64)
		assert.Equal(t, state.Value, location.Query().Get("state"), "the redirect carries the cookie's state")
		assert.True(t, state.HttpOnly)
		assert.Equal(t, http.SameSiteLaxMode, state.SameSite)
		assert.Equal(t, "/", state.Path)
		assert.Equal(t, 600, state.MaxAge)
	})

	t.Run("a callback without a state cookie is a 401", func(t *testing.T) {
		resp := anonymousClient(t).get("/callback?state=abc&code=" + goodAuthCode)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, api.ProblemContentType, resp.Header.Get("Content-Type"))
	})

	t.Run("Discord gets no trace context", func(t *testing.T) {
		const state = "test-state"
		req, err := http.NewRequest(http.MethodGet,
			env.server.URL+"/callback?state="+state+"&code="+goodAuthCode, nil)
		require.NoError(t, err)
		req.Header.Set("Cookie", "oauth_state="+state)
		// The caller's trace: the service continues it, so it has a trace context it could send on.
		req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
		before := discordTraceContexts.Load()

		resp, err := anonymousClient(t).http.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()

		require.Equal(t, http.StatusFound, resp.StatusCode, "signed in, so the token and identity calls ran")
		assert.Equal(t, before, discordTraceContexts.Load(), "no Discord request carried a traceparent")
	})
}

func TestLogout(t *testing.T) {
	t.Run("ends the session", func(t *testing.T) {
		c := newClient(t, defaultTestUser)
		resp := c.send(http.MethodPost, "/logout")
		require.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Empty(t, resp.Header.Get("Location"))
		var cleared *http.Cookie
		for _, cookie := range resp.Cookies() {
			if cookie.Name == testCookieName {
				cleared = cookie
			}
		}
		require.NotNil(t, cleared, "session cookie cleared")
		assert.Equal(t, -1, cleared.MaxAge)

		after := c.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusUnauthorized, after.StatusCode, "the stored session is gone")
	})

	t.Run("succeeds without a session", func(t *testing.T) {
		resp := anonymousClient(t).send(http.MethodPost, "/logout")
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
	})

	// A GET can't end the session, so another site can't sign the user out with a link or a top-level navigation.
	t.Run("a GET does not end the session", func(t *testing.T) {
		c := newClient(t, defaultTestUser)
		resp := c.get("/logout")
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
		assert.Equal(t, http.MethodPost, resp.Header.Get("Allow"))

		after := c.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusOK, after.StatusCode, "the session is still there")
	})

	t.Run("holds when it happens during a refresh", func(t *testing.T) {
		id, value := slowRefreshSession(t, func(store *authn.SessionStore, id string) {
			_ = store.Invalidate(context.Background(), id)
		})
		c := anonymousClient(t)
		c.cookie = testCookieName + "=" + value

		resp := c.do(http.MethodGet, "/todo-lists", nil, nil)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Empty(t, resp.Header.Values("Set-Cookie"), "the session isn't re-issued")
		_, err := authn.NewSessionStore(env.app.Redis).Read(t.Context(), id)
		assert.ErrorIs(t, err, authn.ErrSessionNotFound, "the refresh doesn't bring the session back")
	})
}

// slowRefreshSession stores a session near expiry with slowRefreshToken and returns its id and cookie value. The
// stand-in runs hook while it handles the session's refresh.
func slowRefreshSession(t *testing.T, hook func(store *authn.SessionStore, id string)) (string, string) {
	t.Helper()
	refresh := slowRefreshToken
	value := sessionCookie(t, defaultTestUser, 2*time.Hour, &refresh)
	key, err := env.cfg.Authentication.SigningKey()
	require.NoError(t, err)
	id, ok := authn.NewSigner(key).Verify(value)
	require.True(t, ok)
	store := authn.NewSessionStore(env.app.Redis)
	beforeAnsweringRefresh.Store(slowRefreshToken, func() { hook(store, id) })
	t.Cleanup(func() { beforeAnsweringRefresh.Delete(slowRefreshToken) })
	return id, value
}
