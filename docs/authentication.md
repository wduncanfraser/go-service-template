# Authentication

Users sign in with Discord (OAuth 2.0). The service keeps each session in Valkey, through go-redis (`internal/authn`).
The browser holds only the session's id, in a signed cookie.

## Signing in

- **`GET /login`** generates a random `state`, binds it to the browser with an `oauth_state` cookie, and redirects to
  Discord. The cookie lasts 10 minutes and is `HttpOnly` and `SameSite=Lax`, so it survives the redirect back from
  Discord.
- **`GET /callback`** checks the `state` Discord returns against the cookie before anything else. This stops login CSRF,
  where another site signs the user in to an account of its choosing. It then exchanges the code for tokens, stores the
  session, sets the session cookie, and redirects to `AUTHENTICATION_OAUTH_POSTLOGINREDIRECTURL`.
- **Single-use state.** `/callback` clears the `oauth_state` cookie whatever the outcome.
- **Failures.** A mismatched `state`, denied consent (an `error` and no `code`) or a code Discord refuses (a 400 or 401
  answer) is a 401, not a new login. If Discord can't be reached, or answers with anything else (a 429 included), it's a
  502.

## Sessions

- **Storage.** The session, with the user's OAuth tokens, is stored in Valkey. The tokens never reach the browser. Each
  user's sessions are also listed in an index, for `GET /sessions`. The index expires with the user's last session.
- **Cookie.** The cookie holds the session id, signed (HMAC-SHA256) with `AUTHENTICATION_SESSIONSIGNINGKEY`. It's named
  by `AUTHENTICATION_SESSIONCOOKIENAME`, and it's `HttpOnly`, `SameSite=Lax`, and `Secure` when
  `AUTHENTICATION_OAUTH_CALLBACKURL` is `https`.
- **Lifetime.** A session expires with the user's Discord token. The cookie expires with the session (`Expires`), and is
  re-sent with the new expiry after a refresh.
- **Refresh.** Within a day of expiry, the next request refreshes the tokens with Discord and re-sends the cookie. If
  Discord refuses the refresh (a 400 or 401 answer), the request is a 401 and the user signs in again. The refused
  session isn't deleted: it stays until it expires or the user signs in again, and each request with it tries the
  refresh again. Deleting it could end a session another request has just refreshed. A session with no refresh token is
  used until it expires, then the user signs in again. If Discord can't be reached, or answers with anything else (a 429
  included) or without an expiry, the request goes ahead with the current session, which hasn't expired yet, and the
  next request tries again. A refresh that has started finishes even if the request is cancelled: Discord may already
  have replaced the refresh token.
- **Logout during a refresh.** A refresh stores the new session only if the stored one still has the refresh token it
  used. A logout while a refresh is under way therefore holds: the refresh's request is a 401, and the session isn't
  brought back.
- **Refreshes at the same time.** A page's first calls can all try to refresh the same session. If the provider accepts
  a refresh token only once, the first refresh wins and the others are refused. So a refused refresh reads the session
  again: if another request has already refreshed it, the request uses that session instead of being a 401.

## Requiring a session

A request to `/api/v1` or `/sessions` without a valid session gets a 401. It's checked before routing, so an unknown
path or a wrong method is a 401 too. If Valkey can't be reached to read or save the session, the request is a 500, not
a 401: the user is still signed in, and the outage shows up as server errors.

The service never redirects to `/login`. A frontend sends the user there itself, because a redirect would take its
`fetch` call to Discord's login page.

## Endpoints

- **`GET /sessions`** lists the user's sessions as `{userId, expiration}`.
- **`POST /logout`** deletes the session and its cookie and answers 204, with or without a session. It's a POST so
  another site can't sign a user out: `SameSite=Lax` sends the cookie on a cross-site GET navigation, but not on a POST.
  A frontend calls it with `fetch` and then routes the user itself. If the session can't be deleted, it's a 500: the
  session may still be valid, so the client should try again. The cookie is cleared either way.

Signing in locally needs a Discord application; see [Running Locally](../README.md#running-locally). The cookie,
provider and redirect settings are in [Configuration](../README.md#configuration).

## Replacing sign-in

Discord and server-side sessions are an example. A service behind a central OpenID Connect (OIDC) provider might check a
JWT on each request instead, or leave that to a gateway. The rest of the service doesn't depend on the mechanism.

- **What stays.** Every protected request is authenticated before routing, and one that isn't gets a 401 Problem.
  `Authenticator.RequireSession` (`internal/authn/handler.go`) puts the session on the request's context, and handlers
  take the user's id from it with `authn.RequireUserID`. Services and authorization checks see only that id.
- **What changes.** Replace `RequireSession` with a middleware that verifies the token (with go-oidc's verifier, for
  example) and puts the user's id on the context, and point `RequireUserID` at it. The middleware is wired in
  `internal/app/router.go`, and the authenticator built in `internal/app/app.go`. Change the contract's `SessionCookie`
  security scheme to match (`type: http` with `scheme: bearer`, for a JWT).
- **What goes away with JWTs.** The Discord client, the session store, the session cookie and its settings, and
  `/login`, `/callback`, `/logout` and `/sessions`. Sessions are the only use of Valkey, so it goes too.
- **User ids.** OpenFGA's relationships name users by id. If the new provider's ids (a JWT's `sub`) differ from
  Discord's, the existing relationships need migrating.
