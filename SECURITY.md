# Security

## Reporting

Report vulnerabilities privately via GitHub Security Advisories on
`plauderparty/butler`. Do not open a public issue for a suspected
vulnerability.

## Threat model

The bot holds:

- Access and refresh tokens for its own Matrix device, encrypted at rest.
- The Olm/Megolm private keys for that device.
- PocketBase superuser-adjacent configuration (groups, grants, tools).

The Matrix session payload is sealed with a key derived from
`MATRIX_CRYPTO_PICKLE_KEY`. Anyone with both the database/backup and that key
can read encrypted history the bot has seen and impersonate the bot until the
device is logged out. Treat `data.db`, `MATRIX_CRYPTO_PICKLE_KEY` and backups
as top-tier secrets, and keep the key separate from backups. The interactive
password is never stored.

## Hardening checklist

- Keep the dashboard bound to `127.0.0.1` or behind TLS with authentication.
- Create the PocketBase superuser before exposing the port; enable MFA.
- Use the Caddy profile (`--profile tls`) or a VPN for remote access.
- Enable PocketBase settings encryption: set
  `PB_SETTINGS_ENCRYPTION_ENV=PB_SETTINGS_KEY` and a 32-byte key.
- Store `.env` with mode `0600`, owned by the deploy user.
- Encrypt backups at rest and restrict access.
- Run one replica against one data volume.
- Revoke the session and run `make login` if credentials may have leaked. Do not
  delete or replace the device; that loses access to encrypted history.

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
- Invites require an admin inviter and a plugin/core claim; unknown authority is
  manual. Remote invites are disabled by default.
- The public website is fail-closed and never lists unverified rooms.

## Dependencies

PocketBase (MIT), mautrix-go (MPL-2.0), go.mau.fi/util (MPL-2.0) and their
transitive dependencies are tracked in `go.sum`. `make vuln` runs
govulncheck. Dependabot opens grouped update PRs.
