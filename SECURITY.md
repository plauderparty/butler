# Security

## Reporting

Report vulnerabilities privately via GitHub Security Advisories on
`plauderparty/butler`. Do not open a public issue for a suspected
vulnerability.

## Threat model

The bot holds:

- The appservice registration shared secrets (`as_token`, `hs_token`). The
  `as_token` can impersonate the bot MXID in its namespace; the `hs_token`
  authenticates homeserver pushes to Butler.
- A device-scoped Matrix access token derived through
  `m.login.application_service` and the Olm/Megolm private keys for that
  device. E2EE key material is stored in `data.db`.
- PocketBase superuser-adjacent configuration (groups, grants, tools).

Anyone with the registration file and access to the homeserver can impersonate
the bot; treat the registration as a root-level secret. The E2EE store is
protected by a key derived from `MATRIX_CRYPTO_PICKLE_KEY`; anyone with both
`data.db` and that key can read encrypted history the bot has seen. Treat
`data.db`, `MATRIX_CRYPTO_PICKLE_KEY`, the registration file and backups as
top-tier secrets, and keep the key separate from backups. No interactive
password or refresh token is stored.

## Hardening checklist

- Keep the dashboard bound to `127.0.0.1` or behind TLS with authentication.
- Create the PocketBase superuser before exposing the port; enable MFA.
- Use the Caddy profile (`--profile tls`) or a VPN for remote access.
- Enable PocketBase settings encryption: set
  `PB_SETTINGS_ENCRYPTION_ENV=PB_SETTINGS_KEY` and a 32-byte key.
- Store `.env` with mode `0600`, owned by the deploy user.
- Encrypt backups at rest and restrict access.
- Run one replica against one data volume.
- Rotate the registration tokens (`butler appservice registration` preserves
  them, so edit/regenerate both tokens and update the homeserver) if the
  registration may have leaked. Protect the Unix socket/plain-HTTP endpoint
  with filesystem permissions or a private network; do not expose it publicly
  without a TLS-terminating proxy. Do not delete or replace the device; that
  loses access to encrypted history.

## E2EE

- `-tags goolm` and `CGO_ENABLED=0` are used for the release build.
- The bot never sends plaintext to a room that the crypto state store reports
  as encrypted; the outbox dead-letters instead.
- The device fingerprint is exposed in `!status` and `bot_crypto_status`.
- Verification of the bot device is a user-side decision. Document the
  fingerprint to users who require verified devices.

## Public website

The public website is intentionally unauthenticated and read-only. It must
never render private rooms, member names (unless explicitly opted in), device
IDs, fingerprints, auth errors or outbox state. Directory entries are hidden
when Matrix visibility is unverified, stale or disabled. Plugin pages are
trusted code but receive only the public directory/status context and must not
add write endpoints. The site sends a restrictive CSP and serves only local
assets and cached HTML.

## Plugins

Plugins are compiled into the binary and are trusted code. Enabling a plugin is
an administrative action. Plugin event delivery and pages are gated by the
enable flag and optional `plugin_scopes`, but those gates cannot protect
against malicious Go code. Do not load third-party untrusted plugins without
adding an out-of-process sandbox.

## Permissions

- PocketBase API rules are superuser-only for every collection.
- Matrix permissions are enforced in `internal/perms`; the dashboard is not a
  Matrix user portal.
- Audit rows redact arguments by default (`audit_redact_args`).
- Admin commands additionally verify live Matrix power levels before acting.
- Target-changing commands verify power in the target room/space, not just the
  invocation room.
- Room/space/call invites default to `admin` mode: verified room admins are
  accepted, known non-admins rejected and unknown authority is manual. Other
  modes retain allowlist/plugin-claim checks. DMs are never auto-accepted by
  the admin policy. Remote invites are disabled by default.
- The public website is fail-closed and never lists unverified rooms.

## Dependencies

PocketBase (MIT), mautrix-go (MPL-2.0), go.mau.fi/util (MPL-2.0) and their
transitive dependencies are tracked in `go.sum`. `make vuln` runs
govulncheck. Dependabot opens grouped update PRs.
