// Package authn handles authentication: Discord OAuth 2.0 login, server-side sessions in Valkey
// behind an HMAC-signed cookie, and the middleware that puts the signed-in user on the request.
package authn

import (
	"context"
	"time"

	"github.com/wduncanfraser/go-service-template/internal/core/api"
)

// refreshBuffer is how long before expiry a session is refreshed. It is sized for Discord's 7-day
// token lifetime; adjust it to your provider's.
const refreshBuffer = 24 * time.Hour

// UserSession is the server-side session, stored as JSON in Valkey.
type UserSession struct {
	UserID       string    `json:"userId"`
	AccessToken  string    `json:"accessToken"`
	RefreshToken *string   `json:"refreshToken"`
	Expiration   time.Time `json:"expiration"`
}

// ExpiredOrExpiringSoon reports whether the session is past, or within refreshBuffer of, expiry.
func (s UserSession) ExpiredOrExpiringSoon(now time.Time) bool {
	return !now.Before(s.Expiration.Add(-refreshBuffer))
}

type sessionCtxKey struct{}

// WithSession returns ctx carrying the signed-in user's session.
func WithSession(ctx context.Context, s UserSession) context.Context {
	return context.WithValue(ctx, sessionCtxKey{}, s)
}

// SessionFromContext returns the signed-in user's session, if any.
func SessionFromContext(ctx context.Context) (UserSession, bool) {
	s, ok := ctx.Value(sessionCtxKey{}).(UserSession)
	return s, ok
}

// RequireUserID returns the signed-in user's id, or a 401 problem if the request is unauthenticated.
// Routes behind RequireSession always have one; this guards against a route wired without it.
func RequireUserID(ctx context.Context) (string, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return "", api.Unauthorized()
	}
	return s.UserID, nil
}
