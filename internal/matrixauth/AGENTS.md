# internal/matrixauth

Owns interactive Matrix login, encrypted session storage and access-token
renewal. Bot traffic obtains tokens through `Manager`; do not add a second
refresh loop or cache access tokens elsewhere.

## Invariants

- A saved session is bound to its homeserver, MXID and device ID. Never
  replace an existing identity from login; E2EE history depends on it.
- Password input is used once and never persisted or logged.
- Refresh tokens rotate. Persist the new access and refresh pair with the
  revision compare-and-swap before using the access token.
- A refresh is single-flight. Do not call `/refresh` with a consumed token.
- `ErrReauthRequired` is terminal until a new interactive login changes the
  stored revision. Network errors are transient and retried.
- Browser redirects use loopback, random state and PKCE S256 for OAuth. The
  callback listens only on loopback unless the container port mapping supplies
  a loopback-only bridge.
- The encrypted payload is the only place tokens exist at rest. Diagnostics
  expose metadata and sanitized state, never credentials.

## Extending login methods

Implement discovery in `API.Discover`, add a flow in `LoginService`, and
verify the resulting token with `whoami` (MXID and device ID) before calling
`Store.SaveLogin`. Add a fake-homeserver test for success, wrong identity and
refresh behaviour. Token protocols are selected by `RefreshKind`; add a
refresher branch rather than special-casing the running bot.
