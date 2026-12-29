# Butler

Single-homeserver Matrix application-service bot (Go, PocketBase) with a compiled-in feature framework, an optional local AI bridge and an optional read-only public directory.

## Features

| Feature | Default | Access | Purpose |
|---|---|---|---|
| Guard | always | Owner | Only the target Owner may invite Butler; non-owner kicks are reversed. |
| `bot-follow` | off | Owner, Space scope | Follow channels and sub-Spaces of an enabled Space; leave removed managed rooms. |
| `member-follow` | off | Owner, Space scope | Add local Space members to verified channels/sub-Spaces; forced join on Tuwunel, local invite fallback. |
| `space-cleanup` | command-only | Owner, Space scope | Scan stale Space children and prune them after explicit confirmation. |
| `channel-policy` | always | Owner, channel scope | Narrow which features/commands/chat are allowed per channel. |
| `voice-rooms` | off | Owner config, member create/invite, Space scope | Temporary call rooms with owner permissions, sub-Space placement, bot-managed invitations and timed cleanup. |
| `directory` | off | Owner, Space or room scope | Publish top-level communities and standalone public rooms with call presence. |

The bot avatar is the embedded root `logo.jpg`; change rules are in [AGENTS.md](AGENTS.md).

## Permissions and chat boundaries

Matrix is authoritative: roles and capabilities come from room `m.room.power_levels` for the target scope. Space features require Space authority; directory works per Space or per single room. A verified parent Space governs channels inside it. Channel policies only narrow Matrix permissions, never grant them.

Direct chats are limited to configured operators and verified target owners. Other users act in channels where Butler is present. Each feature declares its AI chat mode (`originator` = private request history, `shared` = eligible room members share context); `channel-policy` can disable commands or chat per channel. The model only sees capabilities allowed for the current actor, room and target; all proposals are rechecked by the framework and state changes require sender-bound confirmation.

## Commands

```text
!butler help
!butler bot-follow enable|disable|status [--space <id|alias>]
!butler member-follow enable|disable|status [--space <id|alias>]
!butler member-follow [user] [--space <id|alias>]
!butler space-cleanup scan|prune confirm [--space <id|alias>]
!butler directory list|unlist|status [--space <id|alias> | --room <id|alias>]
!butler channel-policy show|allow|deny|chat|reset <feature> [commands|inherit|allow|deny] [--room <id|alias>]
!butler voice-rooms enable|disable|status [--space <id|alias>]
!butler voice-rooms destination-add|destination-remove <subspace> [--space <id|alias>]
!butler voice-rooms request-channel-set <room> [subspace] [--space <id|alias>]
!butler voice-rooms request-channel-remove <room> [--space <id|alias>]
!butler voice-rooms prefix-set <prefix> [--space <id|alias>]
!butler voice-rooms create <private|public> [users...] [--room <id|alias>]
!butler voice-rooms create-in <private|public> <subspace> [users...] [--room <id|alias>]
!butler voice-rooms invite <users...> [--room <id|alias>]
!butler voice-rooms move <subspace> [--room <id|alias>]
!butler voice-rooms close [room] [--room <id|alias>]
!butler voice-rooms mine [--room <id|alias>]
```

Space chats target that Space subtree; channel chats target the channel; direct chats ask for a target. `--space`/`--room` override. Rich-text room/user mentions resolve via their Matrix links. User-list arguments accept space-separated mentions or comma-separated user IDs/localparts.

- `member-follow` only enrolls local users, never remote users. Explicit leaves/bans are respected.
- `bot-follow` verifies reciprocal Space links for private channels and never manages `#admins:<server>`.
- `space-cleanup` fails closed when a stale child or ownership cannot be verified.
- `voice-rooms` works only inside a configured Space context. Space owners configure destination sub-Spaces and one global request channel plus optional per-sub-Space request channels; members create a temporary room named from their display name and the configured prefix (default `voice-`). Each user can own only one active temporary room globally. Public rooms are restricted to root Space members (so `member-follow` can enroll local members); private rooms are invite-only but remain linked in their destination sub-Space. Butler and the creator receive owner power, so Butler joins and observes MatrixRTC call presence while the creator can invite manually. Rooms expire one minute after their last call participant leaves, or immediately through `close`. Bot-managed invitations/forced joins are limited to live Space members: local users may be force-joined on Tuwunel, remote users receive normal invitations. `VOICE_ROOMS_MAX_INVITES` (default 12) caps cumulative bot-managed invitations per room; other Matrix-client invitations are unaffected. Creation, moves, cleanup kicks, invitations and command replies use bounded framework rate limits.
- `directory` publishes top-level Spaces and their public/listed subtrees plus standalone top-level rooms. Explicit `unlist` overrides automatic public listing. Public pages render only a cached snapshot; failed/stale data hides content.

## Public website

When the directory is enabled, Butler serves a read-only public site in English under `/en/…` and German under `/de/…`; unprefixed routes negotiate from `Accept-Language` and fall back to English.

- `/` shows the three communities and three standalone rooms with the most members as cards.
- `/communities` lists all published communities, 20 per page (`?page=N`).
- `/communities/<slug>` shows one community as a Space/channel tree with inline call participants and a sidebar for community details and current voice activity. Slugs use the first public alias, then the Space name, with a stable short token otherwise.
- `/rooms` lists published standalone public rooms that are not part of any Space, 20 per page. Rooms inside a community appear only on that community page; there is no standalone room detail page.

All pages render only the cached, fresh `publicsite.Snapshot`; disabled, unavailable or stale data fails closed. Activity ranking uses member count; call presence is best-effort display data validated against open MatrixRTC slots, not a ranking signal. See [docs/matrix-conformance.md](docs/matrix-conformance.md) for the supported Matrix specifications and MSCs.

## Assistant

Optional, default off; see `.env.example` and `docker-compose.ai.yml`. It is a local llama.cpp front end, never an authority: model output is one filtered command proposal or short reply. Explicit `!butler` commands work without the model. Chat input is limited to 255 visible characters; follow-up history is bounded, in-memory, scoped by feature mode and expires. Framework rate limits, fair queues and pending limits protect the bot from request floods. See [docs/architecture.md](docs/architecture.md) for boundaries and security model.

## Run, config and release

- Config: environment variables in `internal/config/config.go` and `.env.example`; set `MATRIX_SERVER_NAME` and a stable `MATRIX_DEVICE_ID`/`MATRIX_CRYPTO_PICKLE_KEY` (never change them after first start).
- Registration: `make registration`; share the generated YAML, keep its tokens private, preserve device identity on regeneration.
- Checks: [AGENTS.md](AGENTS.md#checks). UI CSS: `make ui-css`. Compose examples: `examples/compose/http` and `examples/compose/unix`. Ansible example: `deploy/ansible/`.
- Health: `GET /healthz`; `butler healthcheck`.
- Back up `data/butler`; keep one replica per data volume; run the PocketBase dashboard loopback-only or behind TLS+auth.
- Release: `VERSION` is `YYYY.MM.N`; `.github/workflows/release.yml` creates tag, GHCR image and GitHub release from the same commit using `scripts/release.sh`. Database downgrades are unsupported; restore a backup.

E2EE errors such as `Didn't find olm session to encrypt group session` are expected during first key sharing; verify with the affected device before treating them as failures.
