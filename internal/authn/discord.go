package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"golang.org/x/oauth2"

	"github.com/wduncanfraser/go-service-template/internal/config"
)

// DiscordEndpoints are Discord's OAuth endpoints. Tests point them at a stand-in.
type DiscordEndpoints struct {
	Authorize string
	Token     string
	Identity  string
}

// DefaultDiscordEndpoints returns Discord's production endpoints.
func DefaultDiscordEndpoints() DiscordEndpoints {
	return DiscordEndpoints{ //nolint:gosec // public URLs, not credentials
		Authorize: "https://discord.com/oauth2/authorize",
		Token:     "https://discord.com/api/oauth2/token",
		Identity:  "https://discord.com/api/oauth2/@me",
	}
}

// ErrOAuth means the provider rejected the OAuth exchange, identity lookup or token refresh.
var ErrOAuth = errors.New("oauth processing failed")

// ErrProviderUnavailable means the provider couldn't be reached, or answered with a server error or a
// response that couldn't be read.
var ErrProviderUnavailable = errors.New("oauth provider unavailable")

// classifyTokenError wraps an error from the token endpoint: a 400 or 401 answer, the statuses OAuth token
// errors use, is a rejection (ErrOAuth). Anything else (no answer, a 429, a 5xx) means the provider is
// unavailable.
func classifyTokenError(err error) error {
	var retrieve *oauth2.RetrieveError
	rejected := errors.As(err, &retrieve) && retrieve.Response != nil &&
		(retrieve.Response.StatusCode == http.StatusBadRequest ||
			retrieve.Response.StatusCode == http.StatusUnauthorized)
	if rejected {
		return fmt.Errorf("%w: %w", ErrOAuth, err)
	}
	return fmt.Errorf("%w: %w", ErrProviderUnavailable, err)
}

// DiscordProvider performs the Discord OAuth 2.0 authorization-code flow and token refresh.
type DiscordProvider struct {
	oauth       *oauth2.Config
	httpClient  *http.Client
	identityURL string
}

// NewDiscordProvider builds the provider. httpClient is the shared instrumented client.
func NewDiscordProvider(cfg config.OAuth, httpClient *http.Client, endpoints DiscordEndpoints) *DiscordProvider {
	return &DiscordProvider{
		oauth: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.CallbackURL,
			Scopes:       []string{"identify"},
			Endpoint: oauth2.Endpoint{
				AuthURL:   endpoints.Authorize,
				TokenURL:  endpoints.Token,
				AuthStyle: oauth2.AuthStyleInParams,
			},
		},
		httpClient:  httpClient,
		identityURL: endpoints.Identity,
	}
}

// AuthCodeURL is where /login sends the browser. state must be verified on the callback.
func (p *DiscordProvider) AuthCodeURL(state string) string {
	return p.oauth.AuthCodeURL(state)
}

// Exchange trades an authorization code for tokens, looks up the user and builds their session.
func (p *DiscordProvider) Exchange(ctx context.Context, code string) (UserSession, error) {
	token, err := p.oauth.Exchange(p.withClient(ctx), code)
	if err != nil {
		return UserSession{}, fmt.Errorf("exchange code: %w", classifyTokenError(err))
	}
	identity, err := p.identity(ctx, token.AccessToken)
	if err != nil {
		return UserSession{}, err
	}
	var refresh *string
	if token.RefreshToken != "" {
		refresh = &token.RefreshToken
	}
	return UserSession{
		UserID:       identity.User.ID,
		AccessToken:  token.AccessToken,
		RefreshToken: refresh,
		Expiration:   identity.Expires,
	}, nil
}

// Refresh exchanges the session's refresh token for new tokens.
func (p *DiscordProvider) Refresh(ctx context.Context, session UserSession) (UserSession, error) {
	if session.RefreshToken == nil {
		return UserSession{}, fmt.Errorf("%w: session has no refresh token", ErrOAuth)
	}
	// An already-expired token forces the TokenSource to refresh.
	expired := &oauth2.Token{RefreshToken: *session.RefreshToken, Expiry: time.Unix(1, 0)}
	token, err := p.oauth.TokenSource(p.withClient(ctx), expired).Token()
	if err != nil {
		return UserSession{}, fmt.Errorf("refresh token for user %s: %w", session.UserID, classifyTokenError(err))
	}
	// Without an expiry the session would never expire, and every request would refresh it.
	if token.Expiry.IsZero() {
		return UserSession{}, fmt.Errorf("%w: the token response for user %s has no expires_in", ErrProviderUnavailable,
			session.UserID)
	}
	refreshed := session
	refreshed.AccessToken = token.AccessToken
	refreshed.RefreshToken = &token.RefreshToken
	refreshed.Expiration = token.Expiry
	return refreshed, nil
}

type discordIdentity struct {
	Expires time.Time `json:"expires"`
	User    struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	} `json:"user"`
}

func (p *DiscordProvider) identity(ctx context.Context, accessToken string) (discordIdentity, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.identityURL, nil)
	if err != nil {
		return discordIdentity{}, fmt.Errorf("%w: build identity request: %w", ErrOAuth, err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return discordIdentity{}, fmt.Errorf("%w: fetch identity: %w", ErrProviderUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return discordIdentity{}, fmt.Errorf("%w: fetch identity: status %d", ErrOAuth, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return discordIdentity{}, fmt.Errorf("%w: fetch identity: status %d", ErrProviderUnavailable, resp.StatusCode)
	}
	var identity discordIdentity
	if err := json.NewDecoder(resp.Body).Decode(&identity); err != nil {
		return discordIdentity{}, fmt.Errorf("%w: decode identity: %w", ErrProviderUnavailable, err)
	}
	if identity.User.ID == "" {
		return discordIdentity{}, fmt.Errorf("%w: identity response has no user id", ErrProviderUnavailable)
	}
	return identity, nil
}

// withClient makes x/oauth2 use the shared instrumented HTTP client.
func (p *DiscordProvider) withClient(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, p.httpClient)
}
