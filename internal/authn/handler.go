package authn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/core/api"
)

const (
	stateCookieName = "oauth_state"
	stateTTL        = 10 * time.Minute
	stateBytes      = 32
)

// Authenticator owns the session cookie: it serves the login/callback/logout/sessions routes and
// provides RequireSession for protected routes.
type Authenticator struct {
	cookieName    string
	postLoginURL  string
	secureCookies bool
	signer        Signer
	store         *SessionStore
	provider      *DiscordProvider
	errors        api.ErrorWriter
	logger        *slog.Logger
	now           func() time.Time
}

// NewAuthenticator wires the authenticator. Cookies are marked Secure when the OAuth callback is
// served over https.
func NewAuthenticator(
	cfg config.Authentication,
	signer Signer,
	store *SessionStore,
	provider *DiscordProvider,
	logger *slog.Logger,
) *Authenticator {
	return &Authenticator{
		cookieName:    cfg.SessionCookieName,
		postLoginURL:  cfg.OAuth.PostLoginRedirectURL,
		secureCookies: strings.HasPrefix(cfg.OAuth.CallbackURL, "https://"),
		signer:        signer,
		store:         store,
		provider:      provider,
		errors:        api.ErrorWriter{Logger: logger},
		logger:        logger,
		now:           time.Now,
	}
}

// RegisterRoutes adds GET /login, /callback and /sessions, and POST /logout, to mux.
func (a *Authenticator) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", a.login)
	mux.HandleFunc("GET /callback", a.callback)
	mux.HandleFunc("POST /logout", a.logout)
	mux.Handle("GET /sessions", a.RequireSession(http.HandlerFunc(a.sessions)))
}

// RequireSession lets a request through only with a valid session, which it puts on the request
// context; anything else gets a 401 Problem Details, which a frontend can act on (a redirect would
// send its fetch into the provider's login page). A session close to expiry is refreshed first: if
// the provider refuses, the user has to sign in again, unless another request already refreshed the
// session; if it can't be reached, the current session is used and the refresh is tried again on the
// next request. A session with no refresh token is used until it expires. A session store failure is
// a 500, not a 401: the user is still signed in, and the outage shows up as server errors.
func (a *Authenticator) RequireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, ok, err := a.validSession(w, r)
		if err != nil {
			a.errors.WriteError(w, r, err)
			return
		}
		if !ok {
			a.errors.WriteError(w, r, api.AuthenticationRequired())
			return
		}
		next.ServeHTTP(w, r.WithContext(WithSession(r.Context(), session)))
	})
}

// validSession returns the request's session, and false if it has none. The error is a session
// store failure. A refreshed session gets a new cookie, so the browser keeps it until the new expiry.
func (a *Authenticator) validSession(w http.ResponseWriter, r *http.Request) (UserSession, bool, error) {
	ctx := r.Context()
	id, ok := a.sessionID(r)
	if !ok {
		return UserSession{}, false, nil
	}
	session, err := a.store.Read(ctx, id)
	if errors.Is(err, ErrSessionNotFound) {
		return UserSession{}, false, nil
	}
	if err != nil {
		return UserSession{}, false, fmt.Errorf("read session: %w", err)
	}
	if !session.ExpiredOrExpiringSoon(a.now()) {
		return session, true, nil
	}
	if session.RefreshToken == nil {
		// It can't be refreshed, but it's valid until it expires; the store drops it then.
		return session, a.now().Before(session.Expiration), nil
	}
	// A refresh that has started finishes even if the client goes away: Discord may already have replaced the
	// refresh token, and only the stored session has the new one. The HTTP client's and the store's timeouts
	// bound it.
	refreshCtx := context.WithoutCancel(ctx)
	refreshed, err := a.provider.Refresh(refreshCtx, session)
	if errors.Is(err, ErrProviderUnavailable) {
		// The session hasn't expired (its record would be gone): keep using it, and retry next time.
		a.logger.WarnContext(ctx, "token refresh unavailable, keeping the current session",
			slog.String("user_id", session.UserID), slog.Any("error", err))
		return session, true, nil
	}
	if err != nil {
		return a.afterRefusedRefresh(w, r, id, session, err)
	}
	// Stored only if the session still has the refresh token this refresh used, so a logout during it holds.
	replaced, err := a.store.ReplaceRefreshed(refreshCtx, id, *session.RefreshToken, refreshed)
	if err != nil {
		return UserSession{}, false, fmt.Errorf("store refreshed session: %w", err)
	}
	if !replaced {
		return a.afterChangedDuringRefresh(w, r, id, session)
	}
	a.setSessionCookie(w, id, refreshed.Expiration)
	return refreshed, true, nil
}

// afterChangedDuringRefresh handles a refresh whose session changed before it could be stored: a logout deleted it,
// so there's no session, or another request refreshed it first, so that one is used.
func (a *Authenticator) afterChangedDuringRefresh(
	w http.ResponseWriter, r *http.Request, id string, session UserSession,
) (UserSession, bool, error) {
	ctx := r.Context()
	stored, err := a.store.Read(ctx, id)
	if errors.Is(err, ErrSessionNotFound) {
		a.logger.InfoContext(ctx, "session ended during its refresh", slog.String("user_id", session.UserID))
		return UserSession{}, false, nil
	}
	if err != nil {
		return UserSession{}, false, fmt.Errorf("read session: %w", err)
	}
	a.setSessionCookie(w, id, stored.Expiration)
	return stored, true, nil
}

// afterRefusedRefresh handles a refresh the provider refused. Several requests can refresh one session at once,
// such as a page's first calls. With a provider that invalidates a refresh token once it's used, the first refresh
// wins and the others are refused. So a refused refresh reads the session again: if its refresh token has changed,
// another request refreshed it, and that session is used. Otherwise the user has to sign in again.
//
// A refusal that arrives after the winner's provider call but before its store write still finds the old token,
// so that request is a 401.
func (a *Authenticator) afterRefusedRefresh(
	w http.ResponseWriter, r *http.Request, id string, session UserSession, refusal error,
) (UserSession, bool, error) {
	ctx := r.Context()
	stored, err := a.store.Read(ctx, id)
	if err != nil && !errors.Is(err, ErrSessionNotFound) {
		return UserSession{}, false, fmt.Errorf("read session: %w", err)
	}
	if err == nil && stored.RefreshToken != nil && *stored.RefreshToken != *session.RefreshToken {
		a.setSessionCookie(w, id, stored.Expiration)
		return stored, true, nil
	}
	a.logger.WarnContext(ctx, "token refresh failed, re-authentication required",
		slog.String("user_id", session.UserID), slog.Any("error", refusal))
	return UserSession{}, false, nil
}

// sessionID returns the session id from the request's cookie, if it has one with a valid signature.
func (a *Authenticator) sessionID(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(a.cookieName)
	if err != nil {
		return "", false
	}
	return a.signer.Verify(cookie.Value)
}

// login starts the OAuth flow. The state value is bound to this browser by a short-lived cookie and
// checked on the callback, which stops login CSRF.
func (a *Authenticator) login(w http.ResponseWriter, r *http.Request) {
	state := randomToken()
	// Secure is set from config: true whenever the service is reached over https.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // see above
		Name:     stateCookieName,
		Value:    state,
		Path:     "/",
		MaxAge:   int(stateTTL.Seconds()),
		HttpOnly: true,
		Secure:   a.secureCookies,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, a.provider.AuthCodeURL(state), http.StatusFound)
}

func (a *Authenticator) callback(w http.ResponseWriter, r *http.Request) {
	stateCookie, err := r.Cookie(stateCookieName)
	// The state is single use: clear it whatever happens next.
	a.clearCookie(w, stateCookieName)
	if err != nil || stateCookie.Value == "" || stateCookie.Value != r.URL.Query().Get("state") {
		a.oauthFailed(w, r, errors.New("oauth state missing or mismatched"))
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		a.oauthFailed(w, r, errors.New("oauth callback has no code"))
		return
	}
	session, err := a.provider.Exchange(r.Context(), code)
	if err != nil {
		a.oauthFailed(w, r, err)
		return
	}
	id := newSessionID()
	if err := a.store.Write(r.Context(), id, session); err != nil {
		a.errors.WriteError(w, r, err)
		return
	}
	a.setSessionCookie(w, id, session.Expiration)
	http.Redirect(w, r, a.postLoginURL, http.StatusFound)
}

// setSessionCookie sends the signed session id, kept by the browser until the session expires.
func (a *Authenticator) setSessionCookie(w http.ResponseWriter, id string, expires time.Time) {
	// Secure is set from config: true whenever the service is reached over https.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // see above
		Name:     a.cookieName,
		Value:    a.signer.Sign(id),
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   a.secureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

// logout ends the session, if there is one, and clears its cookie. It's a POST so another site can't sign the user
// out: SameSite=Lax sends the cookie on a cross-site GET navigation, not on a POST. A frontend calls it with fetch and
// routes the user itself.
//
// If the session can't be deleted, it's a 500: the session may still be valid, so the client should try again. The
// cookie is cleared either way.
func (a *Authenticator) logout(w http.ResponseWriter, r *http.Request) {
	a.clearCookie(w, a.cookieName)
	if id, ok := a.sessionID(r); ok {
		if err := a.store.Invalidate(r.Context(), id); err != nil {
			a.errors.WriteError(w, r, fmt.Errorf("invalidate session: %w", err))
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// sessionSummary is what /sessions returns: when each of the user's sessions expires. Access and
// refresh tokens stay server-side.
type sessionSummary struct {
	UserID     string    `json:"userId"`
	Expiration time.Time `json:"expiration"`
}

func (a *Authenticator) sessions(w http.ResponseWriter, r *http.Request) {
	userID, err := RequireUserID(r.Context())
	if err != nil {
		a.errors.WriteError(w, r, err)
		return
	}
	sessions, err := a.store.ListByUser(r.Context(), userID)
	if err != nil {
		a.errors.WriteError(w, r, err)
		return
	}
	out := make([]sessionSummary, len(sessions))
	for i, s := range sessions {
		out[i] = sessionSummary{UserID: s.UserID, Expiration: s.Expiration}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// oauthFailed answers a failed callback: 502 when the provider was unavailable, 401 otherwise.
func (a *Authenticator) oauthFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrProviderUnavailable) {
		a.logger.ErrorContext(r.Context(), "oauth provider unavailable", slog.Any("error", err))
		a.errors.WriteError(w, r, api.ProviderUnavailable(err))
		return
	}
	a.logger.WarnContext(r.Context(), "oauth processing failed", slog.Any("error", err))
	a.errors.WriteError(w, r, &api.Error{
		Type:   api.TypeUnauthorized,
		Status: http.StatusUnauthorized,
		Detail: api.MessageUnauthorized,
		Cause:  err,
	})
}

func (a *Authenticator) clearCookie(w http.ResponseWriter, name string) {
	// Secure is set from config: true whenever the service is reached over https.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // see above
		Name: name, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: a.secureCookies, SameSite: http.SameSiteLaxMode,
	})
}

func randomToken() string {
	b := make([]byte, stateBytes)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return hex.EncodeToString(b)
}
