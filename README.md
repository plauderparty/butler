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
- Profile management: display name, avatar upload, device name, presence and
  status message, configurable sync mode.
- Durable outgoing queue with retries and rate-limit handling.
- Invite policy per room kind (`space`, `room`, `dm`, `call`) with
  auto-accept, allowlist, manual approval and deny.
- Space handling: joining a space joins its public/restricted rooms and
  sub-spaces and keeps joining new children. Invite-only children are
  recorded and retried.
- PocketBase-managed permissions: system roles derived from room power levels,
  custom groups, per-tool grants with scopes and conditions, rate limits.
- Tools with a small extension interface, scheduled jobs, reminders and an
  audit log.
- Docker image, Compose stack, Makefile, Ansible example, CI and automated
  releases with tag-based image retention.

## Requirements

- A Matrix account for the bot on your homeserver.
- Docker with Compose v2 (for deployment and for every Make target).
- No local Go toolchain is needed; `make` runs everything in containers.

## Quick start

```bash
git clone https://github.com/plauderparty/butler.git
cd butler
make            # prints the available targets

cp .env.example .env
chmod 600 .env
# edit .env: homeserver, user, device, pickle key, owners

make login      # creates the bot device and prints MATRIX_ACCESS_TOKEN
# put the token into .env, then
make up
```

`make login` uses `MATRIX_PASSWORD` once. Afterwards the access token is the
normal credential; the password can be removed from `.env`.

The default invite policy is `allowlist`. Add your MXID or server to
`MATRIX_AUTO_JOIN_ALLOWLIST` before inviting the bot, otherwise the invite is
rejected.

The dashboard listens on `127.0.0.1:8090` by default. Create the PocketBase
superuser immediately:

```bash
docker compose exec butler /app/butler superuser upsert admin@example.org 'a-long-password'
```

Then open <http://127.0.0.1:8090/_/> (or enable the TLS profile and use a
domain).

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
| `MATRIX_ACCESS_TOKEN` | Dedicated device token (preferred) |
| `MATRIX_PASSWORD` | Only for `butler login` / recovery |
| `MATRIX_DEVICE_ID` | Stable device ID — never change after first start |
| `MATRIX_DEVICE_NAME` | Display name of the device |
| `MATRIX_DISPLAY_NAME`, `MATRIX_AVATAR_FILE`, `MATRIX_AVATAR_MXC` | Profile |
| `MATRIX_PRESENCE`, `MATRIX_STATUS_MSG` | Presence |
| `MATRIX_PROFILE_SYNC_MODE` | `env`, `once`, `off` |
| `MATRIX_E2EE_ENABLED`, `MATRIX_E2EE_REQUIRED` | E2EE switches |
| `MATRIX_CRYPTO_PICKLE_KEY` | 32-byte key protecting stored Olm state |
| `MATRIX_INVITE_*_MODE` | Invite policy defaults |
| `MATRIX_AUTO_JOIN_ALLOWLIST`, `MATRIX_AUTO_JOIN_DENYLIST` | Glob patterns |
| `MATRIX_ADMIN_ROOM_ID` | Alerts and manual approvals |
| `MATRIX_SPACE_MAX_DEPTH`, `MATRIX_JOIN_RATE_PER_SECOND` | Space walking |
| `OWNER_MXIDS` | Implicit owner role |
| `BOT_COMMAND_PREFIXES` | Default `!,/` |

## Permissions in one minute

- **System roles** are implicit: `owner` (`OWNER_MXIDS` or group), `admin`
  (power level ≥ 100 or group), `moderator` (power level ≥ 50 or group),
  `everyone`.
- **Groups** collect subjects: users, rooms, spaces or everyone.
- **Grants** attach a tool, action, effect (`allow`/`deny`), scope
  (`user`/`room`/`space`/`global`), conditions and priority to a group.
- **Tools** can require specific groups via `required_groups`.
- Most specific scope wins; a deny at that specificity wins.

Full explanation, examples and the simulator endpoint are in
[docs/PERMISSIONS.md](docs/PERMISSIONS.md).

## Built-in tools

`help`, `ping`, `status`, `whoami`, `echo`, `note`, `remind`, `warn`, `mod`,
`invite`, `join`, `leave`, `space`, `schedule`, `audit`, `profile`, `config`,
`reload`. See [docs/TOOLS.md](docs/TOOLS.md) for usage and the developer
interface.

## Operations

- Health: `GET /api/butler/health` (no auth), `GET /api/butler/status`
  (superuser).
- Offline, consistent backup: `make backup` (stops the bot, tars `./data`).
- Restore: `make restore FILE=backups/butler-....tar.gz`.
- The PocketBase dashboard also creates `VACUUM INTO` backups; a restore from
  the dashboard replaces `pb_data` and restarts the process.
- Logs: `make logs`.

The repository and image are private. On a server that pulls the image, run
`docker login ghcr.io` with a token that has `read:packages` (or provide
`GHCR_USER`/`GHCR_TOKEN` to your deployment tooling). Making the package
public requires publishing the corresponding GPL source as well.

Runbook details, including token rotation and lost-key recovery, are in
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
`internal/perms` (resolver), `internal/tools` (registry and built-ins),
`internal/jobs` (scheduler), `internal/app` (wiring), `migrations/` (schema and
seeds). [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) shows how to add a tool.

## Versioning and releases

`VERSION` uses `YY.MM.N` (for example `26.11.1`). `make version-bump` derives
the next number from the current month in UTC. Pushing a changed `VERSION` to
`main` builds a multi-arch image, pushes it to GHCR, creates a GitHub release
with generated notes and keeps the four newest release tags plus `latest`.

## Security

The dashboard is an administrative surface: bind it to localhost or put it
behind TLS and authentication, create the superuser before exposing it, and
enable MFA. Backups contain the bot's E2EE private keys. See
[SECURITY.md](SECURITY.md).

## License

GNU GPLv3 or later. Third-party notices are in [NOTICE](NOTICE).
