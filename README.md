# Butler

Single-homeserver Matrix application-service bot (Go, PocketBase) with modular features and an optional read-only public directory.

## Features

| Feature | Default | Role | Purpose |
|---|---|---|---|
| Invite/kick guard | always | Owner | Only the target Owner may invite Butler; owner kicks honoured, non-owner kicks rejoined unless banned. |
| `bot-follow` | off | Owner | Discovers and joins all channels and nested sub-Spaces of an enabled Space; leaves removed/deleted managed rooms. |
| `member-follow` | off | Owner | Adds Space + declared sub-Space members to verified channels and declared sub-Spaces; forced join on Tuwunel, invite fallback elsewhere. |
| `space-cleanup` | command-only | Owner | Finds stale room references in a Space and its sub-Spaces and removes them after explicit confirmation. |
| `directory` | off | Owner | Publishes top-level Spaces and their channels with activity and best-effort call presence. |

The bot avatar is the embedded root `logo.jpg` (change rules in [AGENTS.md](AGENTS.md)).

## Permissions

Fixed hierarchy: `owner > admin > moderator > member` (creator or PL 100 / 50 / 25). A channel with a declared parent Space is governed by verified parent Space owners; channel power levels cannot grant owner authority and unverified parent links fail closed. No allowlist, approval or global operator overrides target ownership. Unknown invite authority uses a quarantined temporary join and is rejected if not owned; DMs only from configured operators or verified Space/room owners.

## Commands

```text
!butler help
!butler bot-follow enable|disable|status [--space <id|alias>]
!butler member-follow enable|disable|status [--space <id|alias>]
!butler member-follow [user] [--space <id|alias>]
!butler space-cleanup scan [--space <id|alias>]
!butler space-cleanup prune confirm [--space <id|alias>]
!butler directory list|unlist|status [--space <id|alias> | --room <id|alias>]
```

Space chat targets that Space + declared subtree (keeping reciprocal verification for private channels); channel targets that channel; `--space`/`--room` override; DM prompts for target unless passed. Targets accept full `!id:server` room IDs or `#alias:server` aliases. Rich-text Matrix room and user mentions (such as Sable's clickable room pills) are resolved from their `matrix:` or `matrix.to` link targets rather than their visible labels; bare aliases without a server are rejected with a usage hint.

`member-follow` reports forced-join or invite mode and includes the enabled Space and its declared sub-Spaces. Without a user it queues all eligible local members; `<user>` joins one local user into every verified channel and declared sub-Space under the target Space without requiring Space membership (`kalle` -> `@kalle:<bot server>`). Bans/explicit leaves are skipped. Only users on Butler's own homeserver are enrolled: local users are added by Tuwunel admin join when available, otherwise by invitation; remote users are never invited, and explicit remote targets are rejected and stale enrollment jobs for them are removed. Member state is refreshed from the homeserver once after each connection/reconnect and before membership decisions, and forced joins are verified against live state before being reported. `bot-follow` recursively discovers channels and sub-Spaces up to `space_max_depth`, joins unknown children first, follows declared sub-Spaces, verifies reciprocal links before managing private channels, and joins enabled parent Spaces when Butler is added to a sub-Space; private channels on non-Tuwunel homeservers need an owner invite for `bot-follow`. On startup and reconnect, authoritative room metadata snapshots refresh Space hierarchy and routing servers, removing cached child entries whose state events no longer exist in the Space snapshot; joins route through declared `m.space.child`/`m.space.parent` `via` servers (or a legacy room ID's server) and never invent Butler's own server for modern serverless room IDs. Children whose room the homeserver explicitly reports as unknown (`M_NOT_FOUND`) are marked unresolved with a long recovery interval instead of repeated join warnings, recover immediately when their `via` metadata changes, and are listed with their direct parent Space in `bot-follow status`. Both follow features share the same framework Space-walk utility. The local homeserver admin room (`#admins:<server>`) is never targeted or managed by either follow feature; if Butler is added there manually for Tuwunel admin API access, it remains a member.

`space-cleanup` is an explicit owner-only command rather than a background worker. `scan` inspects the target Space and all declared joined sub-Spaces and reports stale `m.space.child` references: missing rooms are verified through the read-only Tuwunel admin room endpoint (failing closed when unavailable or unsupported), and tombstoned/upgraded rooms come from cached `m.room.tombstone` state. For each parent Space it re-checks the caller's Owner role and Butler's power level for sending `m.space.child`; unowned Spaces, unjoined sub-Spaces and unverifiable targets are reported as skipped/unverified. Scan is read-only: when Butler lacks room power but the Tuwunel admin API is available, it reports that confirmed prune will grant Butler room-admin permission via Tuwunel's `make_room_admin` endpoint. `prune confirm` performs that grant once per parent Space only for already-verified owners and stale targets, verifies the refreshed power level, and then sends the spec-defined empty-content `m.space.child` state event; it never deletes rooms and fails closed when elevation or verification fails.

## Optional local assistant

Off by default. The optional `docker-compose.ai.yml` overlay adds a local `llama.cpp` server for Qwen3.5 0.8B on one CPU quota, with no published port. `make up-ai` starts both and `make logs-ai` follows them. For a direct Compose invocation, source `versions.env` first so the pinned image version is exported, then run `docker compose -f docker-compose.yml -f docker-compose.ai.yml up -d`. The entrypoint downloads the pinned GGUF into a persistent volume, verifies its SHA-256 checksum, removes the superseded model only after verification, and then starts the server. Changing the model URL and checksum in `.env` and recreating the containers performs the switch automatically. Model and inference failures leave Butler running with its normal commands.

The assistant is a natural-language front end, not an authority. Feature commands declare their parameters, target kinds and whether they read or change state in one place; the bot generates its CLI help, argument validation, local-model schema and prompt from those declarations. The model returns one structured command proposal or a short reply. Proposed commands then use the same target resolution, hardcoded role checks, handlers and responses as explicit commands; the model cannot construct command syntax, invoke handlers or report a result. Commands that change state require a framework-generated preview and an explicit `yes` from the same sender, with permissions rechecked when confirming.

By default, group rooms are considered only when Butler is mentioned and the sender is at least a moderator in that room; this also applies to confirmation replies. Regular members are ignored, even for the length warning. Features can register additional address triggers, such as a keyword or listening to all messages, through `Host.ChatTrigger`; triggers only decide whether a message addresses the assistant and never change sender eligibility, permissions or confirmations. Direct chats retain the existing operator/verified-owner admission rule and need no mention. Chat input is limited to 255 visible characters after removing the bot mention; explicit `!butler` commands are unaffected. A longer eligible message gets a short explanation with the 255-character limit and its actual length only while the model is enabled and ready; otherwise it is dismissed. Explicit commands always work regardless of model availability.

Follow-up context is short, ephemeral and in memory only: up to the last two accepted exchanges within a small character budget, keyed by room and shared by that room's eligible members. It never contains ordinary unaddressed room traffic, is not persisted or logged, and expires after five minutes. Pending target prompts and confirmations remain scoped to the sender. The AI service never receives credentials or database access, uses no environment HTTP proxy, and model request content is not logged.

## Public directory

Off by default; requires `PUBLIC_DIRECTORY_ENABLED=true`. A top-level Space has no structural Matrix parent: neither its own `m.space.parent` nor a known Space's `m.space.child` references another Space. A top-level community, its sub-Spaces and its channels are listed automatically when publicly joinable: `public`, or `restricted`/`knock_restricted` through a chain that ends in a publicly joinable Space. Invite-only, request-access-only (`knock`) and other non-public entries require an owner `!butler directory list`; explicit `!butler directory unlist` hides public entries as well. A listed sub-Space remains inside its top-level community, and an unlisted parent hides its subtree instead of promoting children. On startup and reconnect the Matrix framework reconciles `/joined_rooms`, reloads room metadata from the homeserver and persists the recovered Spaces, subspaces and channels, so a reset or missing database recovers automatically. Join-rule and hierarchy changes from Matrix events update the listing immediately for joined rooms. Unjoined rooms discovered through the Space hierarchy refresh with the directory refresh interval. Failed/stale metadata refresh or unreconciled room state hides content.

Only top-level communities have pages. A community page contains the complete listed Space tree, including nested sub-Spaces and channels; channels have no separate pages. Community URLs use the first advertised public alias (`#alias:server`, with canonical alias before declared alternates), then the Space name, then the stable opaque token. The opaque token and Matrix room ID always resolve and redirect to the readable address when one exists. Suffixes disambiguate readable name collisions.

The public snapshot exposes cached room metadata, counts and best-effort active MatrixRTC presence from `m.call.member` state and sticky `m.rtc.member` membership events in channels Butler has joined. Per-device memberships are aggregated per user, and stale or expired entries are ignored. Active participants appear under their channel by their room-scoped display name, including in manually listed non-public channels that Butler has joined; user IDs, room-member identifiers, device IDs, call IDs, message content and tokens are never exposed. Presence expires independently and is not a guarantee of audible participation. Channels discovered only through hierarchy metadata without Butler membership cannot report live call presence. Read-only and fail-closed when data is unavailable, stale or unreconciled.

Published Spaces, sub-Spaces and channels may show their Matrix room avatar, with the existing Space, text-room or voice-room icon in a small corner badge. Butler fetches `m.room.avatar` media through its homeserver client, validates and centre-crops it locally, strips metadata by re-encoding to a 128 px PNG, and serves only same-origin content-addressed URLs. SVG, animated images, malformed media and images over the size or dimension limits are ignored, leaving the existing initial or type icon in place. Source `mxc://` URLs never reach the browser. The derivative cache lives in the persistent data directory under `public-avatars/`; unchanged avatars are not downloaded again, and a successful directory refresh removes cached media for entries that are no longer public. Transient refresh failures keep the cache but stop serving images until fresh data is available. The cache is regenerable and does not need to be backed up.

The website at `/` always shows Butler's Overview, with the directory state and a table of top-level communities when available. `/status` publishes only an operational/degraded summary and coarse affected areas, never raw diagnostics. English and German are supported under `/en/…` and `/de/…`; unprefixed routes negotiate from `Accept-Language` and fall back to English. The language chooser, footer communities and localised Plauder.Party imprint/privacy links stay within the selected language.

## Run and deploy

- Config: `.env.example`, `internal/config/config.go`. Set `MATRIX_SERVER_NAME`; generate `MATRIX_CRYPTO_PICKLE_KEY` with `openssl rand -base64 32`; runtime MXID `@<sender_localpart>:<MATRIX_SERVER_NAME>`. Never change `MATRIX_DEVICE_ID` or pickle key after first start.
- Registration: `make registration` (or `butler appservice registration`); share YAML with the homeserver; tokens preserved on regeneration. Regenerations include `io.element.msc4190: true` for appservice device management; reload the homeserver after regenerating an older registration.
- Make targets: `make help`; runtime `make env dev up down logs ps backup restore`; checks/build in [AGENTS.md](AGENTS.md#checks); `make ui-css` for CSS; release targets below.
- Ansible: see `deploy/ansible/playbook.yml`, `deploy/ansible/inventory.example.yml` and `deploy/Caddyfile`; supply domain/vault secrets via inventory/vault and allow TCP 80/443 for ACME.
- Compose examples: `examples/compose/http` and `examples/compose/unix`. From the example dir: `cp .env.example .env; chmod 600 .env`; edit `.env` and `tuwunel.toml`; create dirs:
  ```bash
  install -d -m 2770 -o 10001 -g 10000 appservice
  install -d -m 0700 -o 10001 -g 10000 data/butler
  install -d -m 0700 -o 10002 -g 10000 data/tuwunel
  # unix only:
  install -d -m 2770 -o 10001 -g 10000 run/butler
  install -d -m 2770 -o 10002 -g 10000 run/tuwunel
  ```
  Then `docker compose up -d`; inspect `docker compose logs registration` / `-f butler`; create superuser with `docker compose exec butler /app/butler superuser upsert admin@example.test '<password>'`. Registration contains shared tokens (mode `0640`); regenerate + restart on identity/URL/event-mode changes. Back up `data/butler`; put a TLS reverse proxy in front of Tuwunel as needed.

Health: `GET /healthz`; `/app/butler healthcheck` (no config/DB load). Log components: `matrix`, `guard`, `feature.*`, `publicsite`, `avatar`, `assistant`.

## E2EE troubleshooting

`Didn't find olm session to encrypt group session` is logged by mautrix for each recipient device when a new Megolm session is shared and no Olm session exists yet. Butler then claims a one-time key, creates the Olm session and sends the room key in a second pass. The warning is therefore expected on the first share after startup or rotation and harmless when the recipient can decrypt messages. Treat it as a failure only if the recipient cannot decrypt or reports `m.room_key.withheld` with code `m.no_olm`; in that case check that the affected device still exists and has uploaded one-time keys. Never change `MATRIX_DEVICE_ID` or `MATRIX_CRYPTO_PICKLE_KEY` to resolve key sharing.

If `data.db` is deleted or the local crypto tables are lost, old encrypted history is permanently unreadable. Butler treats that as a fresh E2EE state: it ignores undecryptable old events and replaces the stale device identity and keys for the configured `MATRIX_DEVICE_ID` on the homeserver, keeping the same ID even when the server cannot delete devices and key replacement must happen through appservice login. Do not change `MATRIX_DEVICE_ID` or `MATRIX_CRYPTO_PICKLE_KEY` for this case. The duplicate upstream mautrix `Failed to decrypt event` warning is filtered so Butler's reset-aware callback is the single reporting path: undecryptable events older than the local reset are logged at debug only, while live failures remain warnings.

## Release

`VERSION` is `YYYY.MM.N` (UTC month; N starts at 1 and increments by 1; a late previous-month release keeps that month's sequence). `make version-bump` writes the next current-month version; commit with released code and PR. `.github/workflows/release.yml` runs on VERSION push to `main` or manual dispatch and runs no tests. A release is complete only when tag `VERSION`, GHCR `linux/amd64` image with matching OCI version/revision labels, and published GitHub release exist for the same source commit; `scripts/release.sh state` classifies `new|resume|complete|conflict` and conflicts stop without overwriting. Order: create tag -> build/push/verify image -> GitHub release with commit-based notes + digest -> move `latest` only if newest published -> prune to 4 newest releases/tags/images (protect current + `latest`). Missing image/release/`latest` is repairable; wrong-source tag/release is not. Pin exact versions for stability; only the 4 newest release images remain; database downgrades are unsupported (restore backup). Before merging a version bump run all [AGENTS.md](AGENTS.md#checks) targets plus `make build`, `make release-test release-check prune-releases`, and `bash scripts/test-image.sh "ghcr.io/plauderparty/butler:$(cat VERSION)"` (`prune-releases` dry-run needs `gh` auth). Recover an interrupted release by rerunning the workflow manually from `main`.
