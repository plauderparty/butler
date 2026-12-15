# butler

A single-homeserver Matrix butler bot with a [PocketBase](https://pocketbase.io)
backend. It is a normal Matrix client with end-to-end encryption — no
appservice, no double puppeting, no public Matrix endpoint.

```
Matrix homeserver ◄── /sync, /send, /profile, /presence ──┐
                                                          │
                        ┌─────────────────────────────────┴──────────┐
                        │ one Go binary                              │
                        │                                            │
                        │  PocketBase dashboard + API + cron         │
                        │  Matrix client (mautrix-go, goolm E2EE)    │
                        │  event bus, plugin host, public website     │
                        │  permission resolver, tools, jobs, outbox  │
                        │                                            │
                        │  pb_data/data.db                           │
                        │    PocketBase collections                  │
                        │    mautrix state + E2EE key material       │
                        └────────────────────────────────────────────┘
```

One database file means one backup covers both the configuration and the
crypto keys. See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for the
reasoning and the event flow.

## Features

- Matrix client login with a dedicated device, Olm/Megolm E2EE (`goolm`,
  CGO-free builds).
- Profile management: display name, device name, presence and status message,
  plus a synchronized avatar folder with configurable sync mode.
- Durable outgoing queue with retries and rate-limit handling.
- Invite policy per room kind (`space`, `room`, `dm`, `call`) with
  auto-accept, allowlist, manual approval and deny.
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

- A Matrix account for the bot on your homeserver.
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
# edit .env: homeserver, user, device, pickle key, owners

make login      # browser OIDC/SSO or username + password
make up         # or: make dev for live reload and combined container logs
```

`make login` discovers the homeserver's available methods. Browser sign-in
uses native OIDC when advertised, with Matrix SSO as a fallback. The password
method prompts without echo and is never stored. The verified session and its
refresh token are encrypted and saved in the database, so there is no token
to copy into `.env`.

The bot renews access tokens in the background and keeps the same device and
E2EE state. `make login` can be run again while the bot is running to replace
a revoked session without restarting it. For an SSH session where the browser
cannot reach the local callback, paste the final redirect URL into the
terminal. The callback listens on `127.0.0.1:8765` by default; override it
with `make login BUTLER_LOGIN_PORT=...`.

The default invite policy is `allowlist`. Add your MXID or server to
`MATRIX_AUTO_JOIN_ALLOWLIST` before inviting the bot, otherwise the invite is
rejected.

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
| `MATRIX_HOMESERVER_URL` | Base URL of the homeserver |
| `MATRIX_USER_ID` | Bot MXID |
| `MATRIX_DEVICE_ID` | Stable device ID — never change after first start |
| `MATRIX_DEVICE_NAME` | Display name of the device |
| `MATRIX_DISPLAY_NAME` | Profile display name |
| `MATRIX_AVATAR_DIR`, `MATRIX_AVATAR_SYNC_INTERVAL` | Managed avatar folder and check interval (defaults to `$PB_DATA_DIR/avatar`, 30s) |
| `MATRIX_PRESENCE`, `MATRIX_STATUS_MSG` | Presence |
| `MATRIX_PROFILE_SYNC_MODE` | `env`, `once`, `off` |
| `MATRIX_E2EE_ENABLED`, `MATRIX_E2EE_REQUIRED` | E2EE switches |
| `MATRIX_CRYPTO_PICKLE_KEY` | 32-byte key protecting Olm state and the saved login |
| `MATRIX_INVITE_*_MODE` | Invite policy defaults |
| `MATRIX_AUTO_JOIN_ALLOWLIST`, `MATRIX_AUTO_JOIN_DENYLIST` | Glob patterns |
| `MATRIX_ADMIN_ROOM_ID` | Alerts and manual approvals |
| `MATRIX_REQUIRE_ADMIN_INVITES`, `MATRIX_ALLOW_REMOTE_INVITES` | Invite authority and federation |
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

Runbook details, including session renewal, re-authentication and lost-key recovery, are in
[docs/OPERATIONS.md](docs/OPERATIONS.md). A Docker/Ansible deployment example
lives in [deploy/ansible](deploy/ansible).

## Development

```bash
make test        # unit tests
make lint        # golangci-lint
make vuln        # govulncheck
make deps-update # update modules in compatibility order, then verify
```

Layout: `internal/matrix` (client, sync, invites, spaces, outbox),
`internal/events` (bus), `internal/plugin` + `plugins/` (plugin host and
modules), `internal/directory` (public directory), `internal/ui` (website),
`internal/perms`, `internal/tools`, `internal/jobs`, `internal/app`, and
`migrations/`. [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) shows how to add a
tool or plugin.

## Versioning and releases

`VERSION` uses `YY.MM.N` (for example `26.11.1`). `make version-bump` derives
the next number from the current month in UTC. Pushing a changed `VERSION` to
`main` builds a multi-arch image, pushes it to GHCR, creates a GitHub release
with generated notes and keeps the four newest release tags plus `latest`.

## Security

The dashboard is an administrative surface: bind it to localhost or put it
behind TLS and authentication, create the superuser before exposing it, and
enable MFA. The public website is intentionally unauthenticated and read-only;
it must remain free of private room data. Backups contain the bot's E2EE
private keys. See [SECURITY.md](SECURITY.md) and
[docs/DIRECTORY.md](docs/DIRECTORY.md).

## License

GNU GPLv3 or later. Third-party notices are in [NOTICE](NOTICE).
