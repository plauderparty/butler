# Operations

## First deployment checklist

1. Create the Matrix user (for example `@butler:example.org`). Do not use a
   personal account.
2. Copy `.env.example` to `.env`, set `MATRIX_HOMESERVER_URL`,
   `MATRIX_USER_ID`, `MATRIX_DEVICE_ID`, `MATRIX_CRYPTO_PICKLE_KEY`,
   `OWNER_MXIDS` and `MATRIX_AUTO_JOIN_ALLOWLIST` (your MXID or server).
   With the default allowlist policies an empty list rejects every invite.
3. `make login` and sign in. Butler detects OIDC, Matrix SSO or password
   support and saves the verified session in the database.
4. `make up`.
5. Create the dashboard superuser and enable MFA:
   `docker compose exec butler /app/butler superuser upsert you@example.org 'password'`.
6. Keep `PB_HTTP_ADDR`/`BUTLER_BIND_ADDR` on `127.0.0.1` or put the TLS
   profile in front of it.
7. Invite the bot to the admin room and set `MATRIX_ADMIN_ROOM_ID`.
8. Adjust `admin_power_level`/`moderator_power_level` and grants in the
   dashboard.

## Invariants

| Value | Rule |
|---|---|
| `MATRIX_DEVICE_ID` | Never change after the first start. It is part of the E2EE identity. |
| `MATRIX_CRYPTO_PICKLE_KEY` | Never change. It decrypts the stored Olm account, sessions and Matrix login. |
| `data.db` | Contains the Olm account, sessions and all configuration. Losing it loses encrypted history. |
| One replica | SQLite is single-writer; never run two containers against the same `./data`. |

## Backups

Two supported methods:

1. **Offline archive** — `make backup`. Stops the container, tars `./data`,
   restarts it. Simple and easy to verify.
2. **PocketBase backup** — dashboard → Settings → Backups, or the REST API.
   Uses `VACUUM INTO` and includes the mautrix tables in `data.db`. A restore
   replaces `pb_data`, restarts the process and reopens the database.

Backups contain E2EE private keys and the encrypted Matrix session. The
pickle key is not in the backup. Encrypt backups at rest (S3 SSE, encrypted
volume, `age`/`gpg`), restrict access and keep the key separately.

Recommended: keep the PocketBase backup cron enabled (daily) and ship the
archives off-host, plus a weekly `make backup`.

## Restore

```bash
make restore FILE=backups/butler-20261128T030000Z.tar.gz
```

The bot starts with the restored database. Verify with `!status` that the
device ID and fingerprint match the old ones; a mismatch means an incomplete
restore.

The bot stops its workers before a dashboard restore swaps the file. A failed
restore triggers a process restart automatically; if that also fails, restart
the container.

## Session renewal and re-authentication

The bot refreshes access tokens shortly before expiry and retries a rejected
request once. Refresh tokens are rotated atomically in `data.db`, and every
Matrix request uses the same refresh path. No periodic restart or re-login is
required.

When the server rejects the refresh token (for example after an administrator
revoked the session, or an identity provider reached its absolute session
limit):

1. Run `make login` again. Use the same `MATRIX_DEVICE_ID`.
2. Sign in through the browser or password prompt. The session is saved
   automatically and an already-running bot adopts it without a restart.
3. Check the superuser-only `/api/butler/health` `auth` object: `state`
   becomes `ready` and `last_error` clears.

The device and crypto store stay the same throughout. An identity provider can
still impose an absolute or inactivity-based login lifetime; Butler cannot
extend a session the server is no longer willing to refresh.

## Login troubleshooting

- Both browser methods redirect to a loopback URL. In Docker, `make login`
  publishes that port on `127.0.0.1` only. Override it with
  `make login BUTLER_LOGIN_PORT=9000`.
- If the browser and Butler are on different machines, copy the final redirect
  URL from the browser's address bar after sign-in and paste it into the
  terminal.
- A homeserver must offer native OAuth/OIDC metadata, `m.login.sso`, or
  password login. Butler cannot exchange an unrelated identity provider token
  for a Matrix token by itself.
- A server may decline to issue a refresh token. Login succeeds with a warning,
  but that session cannot renew itself. Prefer OIDC or SSO when available.
- A device-ID mismatch is refused before saving. Never delete or change the
  bot device to work around it; that destroys access to encrypted history.

## E2EE notes

- Users' clients must share room keys with the bot device. Element does this
  for unverified devices by default, but accounts configured to "never send to
  unverified devices" must verify the bot device first. The fingerprint is in
  `!status` and in the `bot_crypto_status` collection.
- Messages to encrypted rooms are refused if the crypto stack is unavailable;
  they are never sent in plaintext.
- A lost pickle key or a fresh `data.db` starts a new device identity. Old
  encrypted messages remain unreadable; this is a Matrix property, not a bug.

## Rejoins and room upgrades

- `MATRIX_AUTO_REJOIN=true` re-joins a public or restricted room after an
  unexpected leave or when the room is missing from `/joined_rooms` at
  startup. It is rate limited to once per room per ten minutes and is
  suppressed for ten minutes after an intentional `!leave`, invite rejection
  or space leave, so it never fights an operator.
- Invite-only and knock rooms are never auto-rejoined; they need a new invite.
- A tombstone (room upgrade) moves jobs, room scopes, grants and space links to
  the replacement room and joins it when `MATRIX_FOLLOW_UPGRADES=true`.

## Space joining

- Accepting a space invite joins public and restricted children.
- Invite-only children are reported as `needs_invite` in `space_children`.
  Invite the bot to that room (or change its join rule) and run
  `!space sync <space>`.
- Knock rooms are recorded as `knocked`; Matrix does not let a bot force a
  knock approval.
- `MATRIX_JOIN_RATE_PER_SECOND` spaces out joins. A large space can take a
  while; progress is persisted and resumes after a restart.
- `MATRIX_LEAVE_CHILDREN_ON_SPACE_LEAVE=true` makes `!space leave` leave child
  rooms that have no other joined parent space.
- Dashboard invite decisions are applied within 15 seconds; `!invite accept`
  is immediate.
- Only room/space admins can invite the bot for non-DM rooms. Unknown inviter
  authority goes to manual approval. Private rooms need an enabled plugin;
  public rooms are claimed by the core directory.
- A hidden space hides its children on the public website. Visibility changes
  are polled from the homeserver directory; join-rule changes trigger an
  immediate refresh. If the directory is stale or unreachable, the website
  hides entries.

## Health and alerts

- `GET /healthz`: minimal liveness for Docker and uptime checks.
- `GET /api/butler/health` (superuser): detailed health, sync age, crypto,
  rooms and outbox.
- `GET /api/butler/status` (superuser): adds crypto, permissions, plugin and
  directory status.
- The Docker/Compose healthcheck probes `/healthz`, never the detailed payload.
- Public website: `GET /` (status + communities), `/c/{slug}` and
  `/r/{slug}`. No auth; it must never contain private data.
- Operational alerts go to `MATRIX_ADMIN_ROOM_ID`: token loss, permanent
  delivery failures, dead jobs, manually pending invites.

## Upgrades

```bash
make pull       # or: git pull && make up
make ps
make logs
```

Database migrations run automatically on start. Downgrades are not supported;
restore a backup instead.

## Troubleshooting

| Symptom | Check |
|---|---|
| Bot online but ignores commands | Room encrypted and crypto not ready (`!status`), permission denied (`!audit`), wrong prefix, or the tool is disabled. |
| Commands work in a DM but not a room | `tools.room_allowed`, grants, or `dm_policy`. |
| Element users cannot decrypt bot messages | Device verification policy, or the bot sent before the room's encryption state was known (`!status`, logs). |
| Space join stuck | `space_children.join_status`, `last_error`, rate limits, invite-only children. |
| Dashboard unreachable | `PB_HTTP_ADDR`, `BUTLER_BIND_ADDR`, firewall, reverse proxy. |
| Public site empty | `!directory status`, `DIRECTORY_ENABLED`, `/publicRooms`, stale/failed refresh in logs. |
| Plugin page 404 | Plugin disabled in `plugins` or no matching `plugin_scopes`. |
| 502 from Caddy | Container unhealthy; `make logs`, `/healthz`, detailed health as superuser. |
| Outbox grows | Homeserver down, token invalid, bot kicked from the target room. Check `bot_outbox.last_error`. |
