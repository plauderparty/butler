# Operations

## First deployment checklist

1. Decide the bot identity. The default registration identity is
   `@butler:<MATRIX_SERVER_NAME>`; change `MATRIX_BOT_LOCALPART` before
   generating the registration if you want another localpart. No normal Matrix
   account is needed: the appservice creates and owns this user. At runtime the
   identity comes from the registration `sender_localpart` + `MATRIX_SERVER_NAME`.
2. Copy `.env.example` to `.env` and set `MATRIX_HOMESERVER_URL`,
   `MATRIX_SERVER_NAME`, `MATRIX_BOT_LOCALPART`, `MATRIX_DEVICE_ID`,
   `MATRIX_CRYPTO_PICKLE_KEY`, `OWNER_MXIDS`, the appservice registration/URL
   settings and invite settings. Butler does not handle TLS for the appservice
   endpoint: use the shared Unix socket or a private plain-HTTP Docker network.
3. Generate the registration YAML (tokens are generated once and preserved on
   later runs; keep mode `0600`, or use `0640` only with a dedicated shared
   group when the homeserver must read it directly):

   ```bash
   make registration
   # or: docker compose run --rm --build butler appservice registration
   # or: butler appservice registration --output /path/registration.yaml
   ```

   Mount the same file into the homeserver. The generated file has mode `0600`
   because it contains `as_token` and `hs_token`.
4. Register it with Tuwunel 2.1.1 using one of:
   - `appservice_dir = "/appservice"` in `tuwunel.toml` (mount the directory
     containing `registration.yaml` at the same path in both containers), then
     restart/reload Tuwunel; or
   - paste the YAML into the admin room with
     `!admin appservices register` (no restart needed).

   The registration's `url` must point at Butler's listener as seen by
   Tuwunel. For the shared Unix socket setup, also set Tuwunel's
   `unix_socket_path = "/run/tuwunel/tuwunel.sock"` and set Butler's
   `MATRIX_HOMESERVER_URL=unix:///run/tuwunel/tuwunel.sock`, mounting the
   socket directory into both containers. Both services need permission on
   each other's socket (`MATRIX_APPSERVICE_SOCKET_MODE`, shared group/user).
5. Start Tuwunel and Butler (`make up`). Verify the appservice endpoints and
   that the bot appears as `@butler:<server>`; Tuwunel creates the sender user
   from `sender_localpart`. If it should be findable via user search, enable
   `show_appservice_users_in_user_directory = true` in Tuwunel.
6. Create the dashboard superuser and enable MFA:
   `docker compose exec butler /app/butler superuser upsert you@example.org 'password'`.
7. Keep `PB_HTTP_ADDR`/`BUTLER_BIND_ADDR` on `127.0.0.1` or put the TLS
   profile in front of it.
8. Invite the bot to the admin room and set `MATRIX_ADMIN_ROOM_ID`.
9. Adjust `admin_power_level`/`moderator_power_level` and grants in the
   dashboard.

## Invariants

| Value | Rule |
|---|---|
| `MATRIX_DEVICE_ID` | Never change after the first start. It is part of the E2EE identity. |
| `MATRIX_CRYPTO_PICKLE_KEY` | Never change. It decrypts the stored Olm account and sessions. |
| `MATRIX_APPSERVICE_REGISTRATION` | Contains the appservice shared secrets and must match what the homeserver loaded. Keep it private and stable. |
| `data.db` | Contains the Olm account, sessions, state and all configuration. Losing it loses encrypted history. |
| One replica | SQLite is single-writer; never run two containers against the same `./data`. |

## Tuwunel appservice registration

Tuwunel 2.1.1 supports appservice YAML files (`appservice_dir`), inline
`[global.appservice.<id>]`, and the live admin-room command. A generated file
for the default identity looks like:

```yaml
id: butler
url: unix:///appservice/butler.sock
as_token: <generated>
hs_token: <generated>
sender_localpart: butler
rate_limited: false
namespaces:
  users:
    - exclusive: true
      regex: '^@butler:example\.org$'
```

With `sender_localpart: butler`, Tuwunel creates the `@butler` account itself,
so no password or normal registration exists. If you change
`MATRIX_BOT_LOCALPART`, regenerate the registration and update Tuwunel; the
old sender user is left in place by Tuwunel. Butler validates that
`sender_localpart` and the exclusive namespace match the derived bot MXID;
runtime identity comes only from the registration plus `MATRIX_SERVER_NAME`.

Butler supports two event transports selected by
`MATRIX_APPSERVICE_EVENT_MODE`:

- `sync` (default): `/sync` is the authoritative event source. The appservice
  HTTP endpoint authenticates homeserver pushes with `hs_token`, validates and
  acknowledges transactions without dispatching them, and answers user queries
  for the bot MXID. This keeps the existing sync-token idempotency and works
  without experimental homeserver flags.
- `transactions`: live room and to-device events are processed synchronously
  from authenticated appservice transactions before acknowledgement, using the
  same inbox ledger, state cache and E2EE crypto machine. On connect Butler
  performs one catch-up `/sync` pass to hydrate state and replay missed events;
  there is no long-polling sync loop. With E2EE this mode requires
  `receive_ephemeral: true` and `org.matrix.msc3202: true` in the registration
  and a homeserver with MSC3202/MSC4203 support (Tuwunel 2.1.1 advertises
  transaction extensions; verify end-to-end E2EE key delivery in your
  deployment). Regenerate the registration after changing the mode so the
  flags are updated; existing tokens are preserved.

## Backups

Two supported methods:

1. **Offline archive** — `make backup`. Stops the container, tars `./data`,
   restarts it. Simple and easy to verify.
2. **PocketBase backup** — dashboard → Settings → Backups, or the REST API.
   Uses `VACUUM INTO` and includes the mautrix tables in `data.db`. A restore
   replaces `pb_data`, restarts the process and reopens the database.

Backups contain E2EE private keys and the appservice E2EE device keys. The
pickle key and registration tokens are not in the backup. Encrypt backups at
rest (S3 SSE, encrypted volume, `age`/`gpg`), restrict access and keep secrets
separately.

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

## Appservice device authentication

Butler authenticates every request with the registration's static `as_token`.
When E2EE is enabled, `cryptohelper` performs an automatic
`m.login.application_service` login for the configured device, so the bot has
a normal device-scoped access token and key material without any interactive
account login. Device identity is bound to `MATRIX_DEVICE_ID` and the crypto
store; a mismatch is refused.

If the homeserver rejects the device-scoped token, Butler re-runs the
appservice device login with the same device ID using `as_token` and retries
without operator action. If the `as_token` or registration itself is wrong,
the connection retries with exponential backoff and
`/api/butler/health` reports `appservice.listener_ready`, `connected` and
`auth_error`. Check that the registration loaded by Tuwunel is byte-for-byte
the same file/tokens as `MATRIX_APPSERVICE_REGISTRATION`.

If the E2EE device was logged out or deleted on the homeserver, encrypted
history cannot be recovered with the old device. Changing `MATRIX_DEVICE_ID`
and `MATRIX_CRYPTO_PICKLE_KEY` starts a new identity but old encrypted
messages stay unreadable. Never change them during normal operation.

## Appservice troubleshooting

- Verify role and permissions understood each other: Butler must be able to
  create/connect to its Unix socket and Tuwunel must be able to connect to it.
  Both containers need the socket directory mounted at the same path (or a
  reachable plain-HTTP network address) and matching group access.
- `GET /_matrix/mau/live` and `/_matrix/mau/ready` on the appservice listener
  report listener liveness/readiness. `POST /_matrix/app/v1/ping` is available
  for homeserver connectivity checks.
- If Tuwunel returns auth errors, regenerate/reload the registration and
  restart Butler only if the file changed; Butler reads it at startup.
- The derived MXID `@<sender_localpart>:<MATRIX_SERVER_NAME>` must be included
  in an exclusive users namespace regex. Startup validation fails fast
  otherwise; edit/regenerate the registration rather than duplicating the
  identity in another variable.
- No TLS is handled by Butler. Do not set an `https://` listen/registration
  URL; use `unix:///...` or `http://...` on a private network or external
  reverse proxy.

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

## Space and room invitations

- The default room/space/call invite mode is `admin`: a verified room or space
  admin can invite the bot without an allowlist entry or plugin claim. Known
  non-admin inviters are rejected. Unknown stripped authority uses a temporary,
  quarantined join and live check; failure means immediate leave and an
  in-memory one-hour `(room, inviter)` cooldown. Command permissions still
  check grants and roles in the target room.
- DMs have no room-admin role and remain governed by the DM mode/allowlist
  (the default empty allowlist rejects them).
- A verified Space-admin invitation also activates Space enrollment by
  default. Butler must be a Tuwunel server administrator for the narrow admin
  join API to add local members; without that capability no forced joins run.
  Room-only invitations never activate enrollment. See
  [SPACE_ENROLLMENT.md](SPACE_ENROLLMENT.md).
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
- A hidden space hides its children on the public website. Visibility changes
  are polled from the homeserver directory; join-rule changes trigger an
  immediate refresh. If the directory is stale or unreachable, the website
  hides entries.

## Health and alerts

- `GET /healthz`: minimal liveness for Docker and uptime checks.
- `GET /api/butler/health` (superuser): detailed health, sync age, crypto,
  rooms, outbox and `appservice` status (`registration_loaded`,
  `listener_ready`, `connected`, `last_error`).
- `GET /api/butler/status` (superuser): adds crypto, permissions, plugin and
  directory status.
- The Docker/Compose healthcheck probes `/healthz`, never the detailed payload.
- Public website: `GET /` (status + communities), `/c/{slug}` and
  `/r/{slug}`. No auth; it must never contain private data.
- Operational alerts go to `MATRIX_ADMIN_ROOM_ID`: authentication/connection
  loss, permanent delivery failures, dead jobs, manually pending invites.

## Upgrades

```bash
make pull       # or: git pull && make up
make ps
make logs
```

Released images are retained for only the four newest releases. Pin an exact
version and upgrade before it leaves that window. The `latest` tag follows the
newest complete release; it never moves backwards for an older repair. The
container runtime has no shell, so use logs, health endpoints, and binary
subcommands such as `/app/butler superuser` instead of interactive shell
commands. Ready-to-adapt HTTP and Unix-socket deployments are in
[examples/compose](../examples/compose/).

Database migrations run automatically on start. Downgrades are not supported;
restore a backup instead. If the registration identity or listen URL changes,
regenerate the YAML and reload the homeserver registration before restarting
Butler.

## Troubleshooting

| Symptom | Check |
|---|---|
| Bot online but ignores commands | Room encrypted and crypto not ready (`!status`), permission denied (`!audit`), wrong prefix, or the tool is disabled. |
| Commands work in a DM but not a room | `tools.room_allowed`, grants, or `dm_policy`. |
| Bot not connecting | `/api/butler/health`: `appservice.registration_loaded`, `listener_ready`, `connected`, `auth_error`; Tuwunel appservice logs and socket permissions. |
| Transaction mode retries pushes | Check logs for processing errors; events are acknowledged only after synchronous processing. A transaction returns 5xx when the bot is still catching up, so Tuwunel retries it. |
| Transactions mode has no /sync long poll | Expected: Butler runs one catch-up `/sync` on connect and then processes live pushes from `/_matrix/app/v1/transactions`. |
| Health says listener not ready | Socket path/parent volume, permissions (`MATRIX_APPSERVICE_SOCKET_MODE`), another process using the socket, or `http://` bind/port conflict. |
| Element users cannot decrypt bot messages | Device verification policy, or the bot sent before the room's encryption state was known (`!status`, logs). |
| Non-admin invite rejected | Expected with `admin` mode. Use a room/space admin or the dashboard manual decision path where applicable. |
| Space join stuck | `space_children.join_status`, `last_error`, rate limits, invite-only children. |
| Dashboard unreachable | `PB_HTTP_ADDR`, `BUTLER_BIND_ADDR`, firewall, reverse proxy. |
| Public site empty | `!directory status`, `DIRECTORY_ENABLED`, `/publicRooms`, stale/failed refresh in logs. |
| Plugin page 404 | Plugin disabled in `plugins` or no matching `plugin_scopes`. |
| 502 from Caddy | Container unhealthy; `make logs`, `/healthz`, detailed health as superuser. |
| Outbox grows | Homeserver down, appservice token rejected, bot kicked from the target room. Check `bot_outbox.last_error`. |
