# Authentication

Signing in with Discord, the session cookie, and the session endpoints.

Authentication is session-based OAuth2 (`golang.org/x/oauth2`) with Discord as the provider. Sessions are stored in
Valkey (go-redis); the browser holds an HMAC-signed session cookie (`internal/authn`).

- **Unauthenticated API calls get a 401.** Every `/api/v1` request and `GET /sessions` without a valid session gets a
  401 Problem Details, checked before the route, so an unknown path or wrong method is a 401 too. A frontend sends the
  user to `/login` itself; a redirect would take its `fetch` into Discord's login page.
- **Sign-in failures.** `/callback` answers 401 when the `state` doesn't match, consent was denied (`error`, no
  `code`) or Discord rejects the code, and 502 when Discord can't be reached or fails. The `oauth_state` cookie is
  cleared on every callback, since a state is single use.
- **OAuth tokens never leave the server.** `GET /sessions` returns `{userId, expiration}` only. Tokens are stored in
  Redis with the session and refreshed automatically when it nears expiry.
- **Login is CSRF-protected.** The OAuth `state` is bound to the browser with a short-lived cookie and checked on
  `/callback`.
- **Logout is a POST.** `POST /logout` deletes the session and its cookie and answers 204, with or without a session.
  It's a POST so another site can't sign a user out: `SameSite=Lax` sends the cookie on a cross-site GET navigation, not
  on a POST. A frontend calls it with `fetch` and then routes the user itself.

Signing in locally needs a Discord application; see [Running Locally](../README.md#running-locally). The cookie,
provider and redirect settings are in [Configuration](../README.md#configuration).
