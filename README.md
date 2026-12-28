# butler

A single-homeserver Matrix butler bot with a [PocketBase](https://pocketbase.io)
backend. It runs as a Matrix application service with end-to-end encryption:
no normal Matrix account, no interactive login, no double puppeting, and no
puppet/ghost bridge.

```
Matrix homeserver ◄── appservice push (unix socket / http) ──┐
                 ◄── /sync, /send, /profile, /presence ──────┤
                                                             │
                        ┌────────────────────────────────────┴─────┐
                        │ one Go binary                            │
                        │                                          │
                        │  PocketBase dashboard + API + cron       │
                        │  appservice endpoint + Matrix client     │
                        │  (mautrix-go, goolm E2EE)                │
                        │  event bus, plugin host, public website  │
                        │  permission resolver, tools, jobs, outbox │
                        │                                          │
                        │  pb_data/data.db                         │
                        │    PocketBase collections                │
                        │    mautrix state + E2EE key material     │
                        └──────────────────────────────────────────┘
```

One database file means one backup covers both the configuration and the
crypto keys. See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for the
reasoning and the event flow.

## Features

- Matrix appservice identity (default `@butler:<server>`, configurable) with
  static tokens, Unix-socket or plain-HTTP endpoint, and no interactive user
  login or refresh tokens.
- Dedicated E2EE device using `m.login.application_service`, Olm/Megolm E2EE
  (`goolm`, CGO-free builds).
- Profile management: display name, device name, presence and status message,
  plus a synchronized avatar folder with configurable sync mode.
- Durable outgoing queue with retries and rate-limit handling.
- Invite policy per room kind (`space`, `room`, `dm`, `call`) with
  admin-only, auto-accept, allowlist, manual approval and deny. The default
  room/space/call policy accepts verified room admins only.
- Space handling: joining a space joins its public/restricted rooms and
  sub-spaces and keeps joining new children. Invite-only children are
  recorded and retried.
- PocketBase-managed permissions: system roles derived from room power levels,
  custom groups, per-tool grants with scopes and conditions, per-room/space
  overrides and rate limits.
- Compiled-in plugin host with a bounded internal event bus, enable/scope
  gates, public plugin pages and invite claims.
- Public read-only website generated from the homeserver's public room
  directory, with fail-closed visibility, in-memory page caching and a
  minified version of the Plauder.Party website CSS.
- Tools with a small extension interface, scheduled jobs, reminders and an
  audit log.
- Docker image, Compose stack, Makefile, Ansible example, CI and automated
  releases with tag-based image retention.

The public site's visibility contract and cache behaviour are documented in
[docs/DIRECTORY.md](docs/DIRECTORY.md); plugins are documented in
[docs/PLUGINS.md](docs/PLUGINS.md).

## Requirements

- A homeserver where you can install an appservice registration (Tuwunel
  2.1.1 with `appservice_dir`, inline config, or `!admin appservices register`;
  Synapse/Conduit work similarly). No normal account is needed for the bot.
- Shared Unix-socket directory (or private plain-HTTP network) between the
  homeserver and Butler. Butler never terminates TLS for this endpoint.
- Docker with Compose v2 (for deployment and for Go Make targets).
- No local Go toolchain is needed; `make` runs Go in containers. The optional
  `make ui-css` target needs Node/npm once.

## Quick start

```bash
git clone https://github.com/plauderparty/butler.git
cd butler
make            # prints the available targets

cp .env.example .env
chmod 600 .env
# edit .env: homeserver URL, server name, device, pickle key, owners,
# appservice registration/listen paths

make registration   # generate/update the appservice registration YAML
make up             # or: make dev for live reload and combined logs
```

`make registration` writes `MATRIX_APPSERVICE_REGISTRATION` with generated
`as_token`/`hs_token` (preserved on later runs), `sender_localpart` and an
exclusive namespace for the default `@butler:<MATRIX_SERVER_NAME>` identity.
Mount the same file/directory into Tuwunel and configure its `appservice_dir`
(or paste the YAML with `!admin appservices register`). For Unix sockets, also
set Tuwunel's `unix_socket_path` and Butler's `MATRIX_HOMESERVER_URL` to the
shared socket. See [docs/OPERATIONS.md](docs/OPERATIONS.md) for the Tuwunel
example and socket permissions.

The default room, space and call invite policy is `admin`: a verified room or
space admin can invite the bot without an allowlist or plugin claim. Known
non-admins are rejected. When stripped state does not expose the inviter's
authority, Butler temporarily joins, verifies live membership and power levels,
and leaves immediately on failure with an in-memory one-hour cooldown. DMs do
not have room admins and remain governed by the DM allowlist policy (empty by
default rejects DMs).

The dashboard listens on `127.0.0.1:8090` by default. Create the PocketBase
superuser immediately:

```bash
docker compose exec butler /app/butler superuser upsert admin@example.org 'a-long-password'
```

Then open <http://127.0.0.1:8090/_/> (or enable the TLS profile and use a
domain). The public status and directory is at <http://127.0.0.1:8090/>.

Secrets can be generated with:

```bash
openssl rand -base64 32   # MATRIX_CRYPTO_PICKLE_KEY
openssl rand -hex 32      # PB_SETTINGS_KEY
```

## Configuration

All connection, identity and profile settings come from the environment.
Policy settings (invites, space behaviour, limits) live in the `bot_settings`
collection and are seeded from the environment on first start; afterwards the
dashboard is authoritative. See [.env.example](.env.example) for the complete
annotated list.

| Variable | Purpose |
|---|---|
| `MATRIX_HOMESERVER_URL` | Homeserver URL (`http(s)://` or `unix:///absolute/path.sock`) |
| `MATRIX_SERVER_NAME` | Homeserver server name used with the registration sender_localpart |
| `MATRIX_BOT_LOCALPART` | Default localpart used when generating a registration (`butler`) |
| `MATRIX_APPSERVICE_ID`, `MATRIX_APPSERVICE_REGISTRATION` | Appservice ID for generation and shared YAML registration file |
| `MATRIX_APPSERVICE_URL` | Endpoint URL written when generating a registration (Unix socket or plain HTTP) |
| `MATRIX_APPSERVICE_SOCKET_MODE` | Unix socket permission mode |
| `MATRIX_APPSERVICE_EVENT_MODE` | `sync` (default) or `transactions` (pushed events + catch-up sync) |
| `MATRIX_DEVICE_ID` | Stable device ID — never change after first start |
| `MATRIX_DEVICE_NAME` | Display name of the device |
| `MATRIX_DISPLAY_NAME` | Profile display name |
| `MATRIX_AVATAR_DIR`, `MATRIX_AVATAR_SYNC_INTERVAL` | Managed avatar folder and check interval (defaults to `$PB_DATA_DIR/avatar`, 30s) |
| `MATRIX_PRESENCE`, `MATRIX_STATUS_MSG` | Presence |
| `MATRIX_PROFILE_SYNC_MODE` | `env`, `once`, `off` |
| `MATRIX_E2EE_ENABLED`, `MATRIX_E2EE_REQUIRED` | E2EE switches |
| `MATRIX_CRYPTO_PICKLE_KEY` | 32-byte key protecting Olm state |
| `MATRIX_INVITE_*_MODE` | Invite policy defaults (`admin`, `allowlist`, `auto_accept`, `manual`, `deny`) |
| `MATRIX_AUTO_JOIN_ALLOWLIST`, `MATRIX_AUTO_JOIN_DENYLIST` | Glob patterns |
| `MATRIX_ADMIN_ROOM_ID` | Alerts and manual approvals |
| `MATRIX_ALLOW_REMOTE_INVITES` | Invite federation |
| `MATRIX_MAX_PENDING_INVITES` | Per-inviter pending cap |
| `MATRIX_SPACE_MAX_DEPTH`, `MATRIX_JOIN_RATE_PER_SECOND` | Space walking |
| `OWNER_MXIDS` | Implicit owner role |
| `BOT_COMMAND_PREFIXES` | Default `!,/` |
| `BOT_COMMAND_USER_PER_MINUTE`, `BOT_COMMAND_ROOM_PER_MINUTE` | Global command ceilings |
| `DIRECTORY_ENABLED`, `DIRECTORY_INCLUDE_REMOTE`, `DIRECTORY_REQUIRE_JOINED` | Public site source |
| `DIRECTORY_SHOW_MEMBER_NAMES`, `DIRECTORY_REFRESH_SECONDS`, `DIRECTORY_STALE_SECONDS`, `DIRECTORY_MAX_ENTRIES` | Public site privacy and cache |

### Avatar sync

Place one PNG, JPEG, WebP or GIF in `$PB_DATA_DIR/avatar` (by default; set
`MATRIX_AVATAR_DIR` to use another folder). No URL or filename is configured.
Butler checks the folder every 30 seconds by default, uploads new content and
restores the file if another client changes the avatar. A file that is invalid,
too large, or accompanied by other files is ignored with a warning.

Removing the image clears the avatar after at least a one-minute settling
period, and only if the server still uses the avatar Butler uploaded. Removing a file after
changing the avatar elsewhere leaves that newer avatar alone. In `once` mode
the check runs only at startup and on `!profile apply`; `off` disables it. In
the default `env` mode it runs continuously.

## Permissions in one minute

- **System roles** are implicit: `owner` (`OWNER_MXIDS` or group), `admin`
  (power level ≥ 100 or group), `moderator` (power level ≥ 50 or group),
  `everyone`.
- **Groups** collect subjects: users, rooms, spaces or everyone.
- **Grants** attach a tool, action, effect (`allow`/`deny`), scope
  (`user`/`room`/`space`/`global`), conditions and priority to a group.
- **Tools** can require specific groups via `required_groups`.
- **Target actions** (`join`, `leave`, `invite`, `space`, directory) verify the
  actor's power in the target room/space. A room admin cannot affect an
  unrelated room.
- Most specific scope wins; a deny at that specificity wins.
- Per-room/space `tool_scopes` can lower rate limits or disable a tool.

Full explanation, examples and the simulator endpoint are in
[docs/PERMISSIONS.md](docs/PERMISSIONS.md).

## Built-in tools

`help`, `ping`, `status`, `whoami`, `echo`, `note`, `remind`, `warn`, `mod`,
`invite`, `join`, `leave`, `space`, `schedule`, `audit`, `profile`, `config`,
`reload`, `directory`. See [docs/TOOLS.md](docs/TOOLS.md) and
[docs/PLUGINS.md](docs/PLUGINS.md).

## Operations

- Public health: `GET /healthz` (minimal, no auth). Detailed
  `GET /api/butler/health` and `GET /api/butler/status` require superuser auth.
- Public site: `GET /` and the directory pages; the PocketBase dashboard is
  still at `/_/`.
- Offline, consistent backup: `make backup` (stops the bot, tars `./data`).
- Restore: `make restore FILE=backups/butler-....tar.gz`.
- The PocketBase dashboard also creates `VACUUM INTO` backups; a restore from
  the dashboard replaces `pb_data` and restarts the process.
- Logs: `make logs`.

The repository and image are private. On a server that pulls the image, run
`docker login ghcr.io` with a token that has `read:packages` (or provide
`GHCR_USER`/`GHCR_TOKEN` to your deployment tooling). Making the package
public requires publishing the corresponding GPL source as well.

Runbook details, including Tuwunel appservice registration, socket setup,
device re-authentication and lost-key recovery, are in
[docs/OPERATIONS.md](docs/OPERATIONS.md). A Docker/Ansible deployment example
lives in [deploy/ansible](deploy/ansible).

## Development

```bash
make test        # unit tests
make lint        # golangci-lint
make vuln        # govulncheck
make deps-update # update modules in compatibility order, then verify
```

Layout: `internal/appservice` (registration, socket/HTTP endpoint, bot
client), `internal/matrix` (sync, invites, spaces, outbox, E2EE),
`internal/events` (bus), `internal/plugin` + `plugins/` (plugin host and
modules), `internal/directory` (public directory), `internal/ui` (website),
`internal/perms`, `internal/tools`, `internal/jobs`, `internal/app`, and
`migrations/`. [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) shows how to add a
tool or plugin.

## Versioning and releases

`VERSION` uses `YYYY.MM.N` (for example `2026.12.1`). The build number starts
at 1 each month and increments by one per release. `make version-bump` writes
the next current-month version for review in a PR.

A changed `VERSION` on `main` creates the immutable version tag, verifies a
`linux/amd64` image built by digest, creates a GitHub release with commit
notes, and moves `latest` only for the newest release. The release job does no
testing; run local/CI checks before merging the version change. Reruns repair missing artifacts without overwriting published
ones. The four newest releases are retained across GitHub releases, tags and
GHCR images; older ones are removed. See
[docs/RELEASING.md](docs/RELEASING.md) and the
[Compose examples](examples/compose/).

## Security

The dashboard is an administrative surface: bind it to localhost or put it
behind TLS and authentication, create the superuser before exposing it, and
enable MFA. The public website is intentionally unauthenticated and read-only;
it must remain free of private room data. Backups contain the bot's E2EE
private keys. See [SECURITY.md](SECURITY.md) and
[docs/DIRECTORY.md](docs/DIRECTORY.md).

## License

GNU GPLv3 or later. Third-party notices are in [NOTICE](NOTICE).
