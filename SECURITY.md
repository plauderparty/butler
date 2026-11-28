# Security

## Reporting

Report vulnerabilities privately via GitHub Security Advisories on
`plauderparty/butler`. Do not open a public issue for a suspected
vulnerability.

## Threat model

The bot holds:

- A Matrix access token for its own device.
- The Olm/Megolm private keys for that device.
- PocketBase superuser-adjacent configuration (groups, grants, tools).

Anyone with the database or backups can read encrypted history the bot has
seen and impersonate the bot until the device is logged out. Treat `data.db`,
`MATRIX_ACCESS_TOKEN`, `MATRIX_CRYPTO_PICKLE_KEY` and backups as top-tier
secrets.

## Hardening checklist

- Keep the dashboard bound to `127.0.0.1` or behind TLS with authentication.
- Create the PocketBase superuser before exposing the port; enable MFA.
- Use the Caddy profile (`--profile tls`) or a VPN for remote access.
- Enable PocketBase settings encryption: set
  `PB_SETTINGS_ENCRYPTION_ENV=PB_SETTINGS_KEY` and a 32-byte key.
- Store `.env` with mode `0600`, owned by the deploy user.
- Encrypt backups at rest and restrict access.
- Run one replica against one data volume.
- Rotate the access token if it may have leaked; the device and keys stay the
  same.

## E2EE

- `-tags goolm` and `CGO_ENABLED=0` are used for the release build.
- The bot never sends plaintext to a room that the crypto state store reports
  as encrypted; the outbox dead-letters instead.
- The device fingerprint is exposed in `!status` and `bot_crypto_status`.
- Verification of the bot device is a user-side decision. Document the
  fingerprint to users who require verified devices.

## Permissions

- PocketBase API rules are superuser-only for every collection.
- Matrix permissions are enforced in `internal/perms`; the dashboard is not a
  Matrix user portal.
- Audit rows redact arguments by default (`audit_redact_args`).
- Admin commands additionally verify live Matrix power levels before acting.

## Dependencies

PocketBase (MIT), mautrix-go (MPL-2.0), go.mau.fi/util (MPL-2.0) and their
transitive dependencies are tracked in `go.sum`. `make vuln` runs
govulncheck. Dependabot opens grouped update PRs.
