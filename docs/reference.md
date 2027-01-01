# Operator reference

Detailed command and behaviour notes for running Butler. Code and tests are authoritative; see [Architecture](architecture.md), [Matrix conformance](matrix-conformance.md) and the [contributor guide](../AGENTS.md). Installation and development tutorials are in the [README](../README.md).

## Features

| Feature | Default | Access | Purpose |
|---|---|---|---|
| Guard | always | Owner | Only the target Owner may invite Butler; non-owner kicks are reversed. |
| `bot-follow` | off | Owner, Space scope | Follow channels and sub-Spaces of an enabled Space; leave removed managed rooms. |
| `member-follow` | off | Owner, Space scope | Add local Space members to verified channels/sub-Spaces (private Butler-managed temporary rooms are excluded; public temporary rooms are enrolled); forced join on Tuwunel, local invite fallback. |
| `space-cleanup` | command-only | Owner, Space scope | Scan stale Space children and prune them after explicit confirmation. |
| `channel-policy` | always | Owner, channel scope | Narrow which features/commands/chat are allowed per channel. |
| `voice-rooms` | off | Owner config, member create/invite, Space scope | Temporary call rooms with owner permissions, destination Space placement, bot-managed invitations and timed cleanup. |
| `auto-voice` | off | Owner config in direct chat | Numbered shared voice-channel ladder with one empty ready channel, stable channel numbers, optional master anchor and manual cross-subspace placement or ordering. |
| `reminder` | off | Member in enabled scope, owner enable/disable and admin management in direct chat | Personal countdown notifications in the conversation where they were created. |
| `moderation` | off | Moderator commands and owner enable/disable in direct chat | Kick, ban and clean up users in a Space or standalone room; automatic adoption of native moderation events is opt-in. |
| `directory` | off | Owner, Space or room scope | Publish top-level communities and standalone public rooms with call presence. |
| `automod` | off | Admin, Space or standalone-room scope | Warn once, then ban for 24 hours and remove recent messages for duplicate spam, emoji floods and upload floods. |
| `engagement` | off | Admin, Space or standalone-room scope | Member leaderboards for messages, words, media, replies and reactions, plus personal stats and milestone celebrations. |

## Permissions and chat boundaries

Matrix is authoritative: roles and capabilities come from room `m.room.power_levels` for the target scope. Space features require Space authority; directory works per Space or per single room. A verified parent Space governs channels inside it. Channel policies only narrow Matrix permissions, never grant them. Newly joined Spaces and standalone rooms start with every opt-in feature disabled; owners enable them from Butler's direct chat. Features that are enabled for a governing Space apply to its verified channels and sub-Spaces unless a closer setting overrides them. Group commands, assistant chat and scheduled notifications all recheck this activation state.

Direct chats are limited to configured operators and verified target owners and are also Butler's administration surface. Configuration, cleanup, directory and policy commands work only there, so owners and administrators see the same member capabilities as everyone else in a group. Other users act in channels where Butler is present. Each feature declares whether it participates in AI chat; `channel-policy` can disable commands or chat per channel. The model sees only capabilities that are applicable to the current state for the actor, room and target; all proposals are rechecked by the framework and state changes require sender-bound confirmation, except the explicit additive temporary voice-room creation action which executes directly after preflight.

## Commands

```text
!butler help [group]
!butler space room list|add <room>|remove <room> [--space <id|alias>]
!butler space subspace list|add <subspace>|remove <subspace> [--space <id|alias>]
!butler space bot enable|disable|status [--space <id|alias>]
!butler space member enable|disable|status [--space <id|alias>]
!butler space member join [user] [--space <id|alias>]
!butler space member [user] [--space <id|alias>]
!butler space cleanup scan|prune confirm [--space <id|alias>]
!butler space voice setup [space] [room] [--space <id|alias>]
!butler space voice enable|disable [--space <id|alias>]
!butler space voice destination-add|destination-remove <space> [--space <id|alias>]
!butler space voice request-channel-set <room> [space] [--space <id|alias>]
!butler space voice request-channel-remove <room> [--space <id|alias>]
!butler space voice prefix-set <prefix> [--space <id|alias>]
!butler voice room create [private|public] [space] [users...]
!butler voice room invite <users...>
!butler voice room move <space>
!butler voice room close [room]
!butler voice room mine
!butler space auto-voice enable <subspace> [prefix] [master] [--space <id|alias>]
!butler space auto-voice disable [--space <id|alias>]
!butler space auto-voice place <channel> <subspace> <first|before|after> [relative] [--space <id|alias>]
!butler space auto-voice status [--space <id|alias>]
!butler directory entry list|unlist|status [--space <id|alias> | --room <id|alias>]
!butler channel policy show|allow|deny|chat|reset <feature> [commands|inherit|allow|deny] [--room <id|alias>]
!butler reminder enable|disable [--space <id|alias> | --room <id|alias>]
!butler reminder set <duration> [content...]
!butler reminder status|cancel
!butler reminder list|remove <users...>|clear [--space <id|alias> | --room <id|alias>]
!butler moderation enable|disable [--space <id|alias> | --room <id|alias>]
!butler moderation ban <user> <1h|24h|7d|30d|permanent> [reason] [--space <id|alias> | --room <id|alias>]
!butler moderation kick <user> [--space <id|alias> | --room <id|alias>]
!butler moderation unban <user> [--space <id|alias> | --room <id|alias>]
!butler moderation restore <user> [--space <id|alias> | --room <id|alias>]
!butler moderation cleanup <user> <1h|1d|1w|30d|all> [--space <id|alias> | --room <id|alias>]
!butler moderation bans [--space <id|alias> | --room <id|alias>]
!butler automod enable <balanced|strict|lenient> [--space <id|alias> | --room <id|alias>]
!butler automod disable [--space <id|alias> | --room <id|alias>]
!butler automod policy <balanced|strict|lenient> [--space <id|alias> | --room <id|alias>]
!butler automod status [--space <id|alias> | --room <id|alias>]
!butler automod lift <user> [--space <id|alias> | --room <id|alias>]
!butler engagement enable [--space <id|alias> | --room <id|alias>]
!butler engagement disable [--space <id|alias> | --room <id|alias>]
!butler engagement top10 [ranking]
!butler engagement top20 [ranking]
!butler engagement stats
!top10 [ranking]
!top20 [ranking]
!stats
```

Commands form a tree. Groups are only labels and ordering: two features may contribute commands under the same group without sharing permissions or channel policy. Paths are unique across the bot. Channel command allowlists use the same canonical path IDs such as `space/voice/enable`.

`!butler reminder status` is an explicit typed command and is not offered to the assistant. Management commands are available only in a direct chat with Butler. Butler uses the sole eligible target automatically and otherwise lists eligible Spaces or rooms; subspaces already managed by their parent are not offered as separate targets. Member commands use the current channel, so no target is needed. `--space`/`--room` remain available as an explicit override in direct chats. Rich-text room/user mentions resolve via their Matrix links. User-list arguments accept space-separated mentions or comma-separated user IDs/localparts.

## Feature notes

- Invitations and kicks: only the target Owner may invite Butler. An Owner kick is honoured; a non-owner kick is reversed unless Butler was banned.
- `member-follow` must be enabled for a Space before manual `join` accepts either one user or all eligible members. It only enrolls local users, rejects protected server accounts, never invites remote users, and excludes private Butler-managed temporary voice rooms while keeping ordinary channels, permanent call rooms and public temporary voice rooms eligible. When enabled, public temporary voice rooms enroll current and newly joined Space members; private temporary rooms remain invite-managed. Explicit leaves/bans are respected.
- `bot-follow` verifies reciprocal Space links for private channels and never manages protected rooms such as the homeserver admin room.
- `space-cleanup` fails closed when a stale child or ownership cannot be verified.
- `space-links` manages only direct hierarchy links. `add` links an existing room or sub-Space and requires current Matrix authority in both ends plus Butler's own write capability; it never creates, joins or invites. `list` shows only verified, non-protected children. `remove` accepts exactly one concrete child at a time, unlinks only that relationship, never deletes either object, and reports any reciprocal parent-link cleanup that could not be completed. Wildcards, `all`, lists and bulk removal are rejected. Protected rooms and rooms Butler cannot verify are never listed.
- `auto-voice` is configured by a Space owner in a direct chat. One ladder belongs to a root Space and targets one verified (sub)Space inside it. The initial channel is `<prefix>1` (default prefix `voice-`). Numbers are stable room identities: occupied or otherwise non-empty channels are never renamed, moved or renumbered. Butler keeps the smallest unused number as the one completely empty, joinable ready channel, removes surplus empty channels and creates a replacement only after surplus channels are frozen. A channel with a live MatrixRTC participant, or any other joined member, is never treated as ready or removed. Empty channels must remain empty for one minute before retirement or reuse, and stale or unknown presence causes no destructive action. An optional ordinary master room anchors new channels immediately after it; moving the master moves the insertion point. Owners may move any managed channel to another subspace of the same root Space or change its order without changing its number or interrupting users. The reconciler respects placement and order made through Matrix clients and only repairs its own incomplete creation or move. Disabling drains the ladder: no new ready channel is created, and existing channels are removed after they become empty. Matrix rooms are not hard-deleted; retirement makes a room unjoinable, removes its Space links and has Butler leave once it is empty.
- `voice-rooms` configures a Space context in a direct chat with Butler. `setup` asks for the request channel explicitly (or use `destination-add` plus `request-channel-set`). In groups, voice commands are limited to member room actions; configuration and enable/disable stay in the direct chat. The assistant only offers setup for an unconfigured Space, enable for a configured disabled Space and disable for an enabled Space. Space owners configure destination Spaces and one global request channel plus optional per-destination request channels; the configured Space itself can also be its own destination, so a request channel inside that Space creates temporary rooms directly as its children. Members create a temporary room named from their display name and the configured prefix (default `voice-`). Each user can own only one active temporary room globally.
  - Public rooms are restricted to the configured Space's members; private rooms are invite-only but remain linked in their destination Space. When `member-follow` is enabled, public temporary rooms are enrolled for current and newly joined local Space members, while private rooms remain invite-managed.
  - Explicit `public`/`private` creation wins. Without a visibility argument, naming invitees implies a private room; typed creation otherwise defaults to public. In chat, the assistant asks private or public when neither visibility nor invitees were given, treats named invitees as private, and uses public only after the user chooses it or says it does not matter.
  - Butler is the Matrix creator with implicit owner power and the requesting member receives explicit owner power, so Butler joins and observes MatrixRTC call presence while the creator can invite manually. Before reporting success, Butler verifies that the requester joined (local forced join when available) or received an invitation; otherwise the new room is rolled back. Temporary rooms include open standard `m.call` MatrixRTC slots in stable and pre-standard event forms at creation time so joins from current and older clients are visible to Butler and the public directory.
  - Chat destinations are resolved by the framework from configuration: a bound or single destination is used automatically, multiple destinations are exposed only as real configured choices (the assistant asks which one when needed), and temporary room creation executes without a separate chat confirmation after preflight. The assistant only offers room management actions that match the actor's live state (for example invite/move/close only for an active room), and receives trusted context facts explaining whether this channel is a request channel or why creation is unavailable. When an actor already owns an active room, verified context says creation is unavailable and guides a request to create-and-invite to the invite action on that existing room, which then asks for confirmation.
  - Rooms expire one minute after their last call participant leaves, or immediately through `close`. Bot-managed invitations/forced joins are limited to live Space members: local users may be force-joined on Tuwunel, remote users receive normal invitations. `VOICE_ROOMS_MAX_INVITES` (default 12) caps cumulative bot-managed invitations per room; other Matrix-client invitations are unaffected.
  - Creation, moves, cleanup kicks, invitations and command replies use bounded framework rate limits.
- `moderation` applies kick, ban and cleanup to a Space and its verified descendants when the room belongs to a Space, and to the room itself only for a standalone room. Authority comes from live power levels in the governing Space and the target must rank below the actor; Butler must independently be able to perform the operation in each destination room. Automatic adoption of native Matrix kicks, bans and unbans is disabled by default per Space or standalone room; an owner enables or disables it in Butler's direct chat, while explicit moderation commands remain available there. Once enabled, native moderation by an authorised Space moderator is adopted when exactly one direct Space governs the channel. A Space kick also records a non-ban restriction so member-follow does not undo it; the restriction clears when the user voluntarily returns. Native bans are permanent because Matrix has no duration; timeouts and cleanup use Butler commands. After a ban Butler asks its author separately whether to delete the previous 24 hours of visible messages, accepting yes/no or another bounded period (including all accessible history) and deleting nothing without an answer. Cleanup is a resumable background obligation with a fixed end time; it does not persist message contents or completed history.
- `automod` is opt-in for a Space community (the Space and all verified descendant Spaces and rooms) or a standalone room. It applies to moderators and members; custodians with a current Admin or Owner role in a room or its governing Space are exempt. Detection covers duplicate or near-duplicate messages in one room or across several, emoji-heavy bursts or an extreme emoji message, and upload count, room fan-out or declared-byte floods. Rolling observations and the single warning are bounded process memory and disappear on restart; the warning starts its silent ten-minute window only after outbox delivery succeeds. A further qualifying violation after delivery creates a durable 24-hour ban intent and removes the user’s messages from the preceding 24 hours in rooms where Butler’s own ban was applied. Ban, removal and timed-lift obligations are deleted when settled; no moderation history is kept. Butler never replaces a human moderator’s ban and only lifts a ban carrying its own obligation marker. Message removal uses Matrix redaction and bounded history reads, so unavailable history, missing power or media blobs retained by a homeserver can make removal incomplete.
- `engagement` derives leaderboards from current Matrix history on demand; it does not persist message, reaction or membership observations. Enabling a Space or standalone room records only the start time and choice. Spaces include verified descendant channels, while a channel inside any Space contributes only to enabled Space boards. Group read commands use the current room and do not disclose disabled scopes; Space boards are shown only to Space members. History scans are bounded, partial scans are labelled, and commands/edits are excluded from counts. Milestones are calculated from the same fresh history and mention the member once per newly crossed threshold; a missed live event after a restart can therefore skip a celebration rather than repeat it.
- `reminder` is disabled by default for every Space and standalone room; an owner must enable it in Butler's direct chat. Once enabled for a governing Space it covers verified channels and sub-Spaces unless a closer setting overrides it. Each user sets one active personal reminder across all conversations, lasting between one minute and 24 hours. Durations are rounded up to the next whole UTC minute, and the 24-hour limit applies to the actual rounded deadline. Notification text is fixed copy plus optional plain text; no model is called at delivery. A successful set starts a five-minute in-memory creation cooldown that survives cancellation and administrative removal but resets when Butler restarts; the typed status command reports the remaining wait. The notification goes only to the source conversation and is skipped when Butler or the user is no longer joined, the room is protected, or the feature is disabled there. Room and Space administrators list and remove reminders only from Butler's direct chat; Space scope follows verified current links, and direct-message reminders remain private to their owner. Pending reminders are durable obligations deleted on dispatch, cancellation or removal; disabling the feature suppresses delivery.
- `directory` publishes top-level Spaces and their listed subtrees plus standalone top-level rooms. Top-level Spaces and standalone rooms are not listed by default; owners must explicitly list them in Butler's direct chat even when they are publicly joinable. Inside a listed Space, public channels and sub-Spaces follow visibility unless explicitly unlisted, and non-public entries require explicit listing. Hierarchy-only child rooms are published only after protected-account membership is verified (or fails closed), and tombstoned Spaces are omitted. Public pages render only one shared in-memory snapshot cached for at most 60 seconds; failed or expired data hides content. No room data is stored in PocketBase.

## Public website

When the directory is enabled, Butler serves a read-only public site in English under `/en/…` and German under `/de/…`; unprefixed routes negotiate from `Accept-Language` and fall back to English.

- `/` shows the three communities and three standalone rooms with the most members as cards.
- `/communities` lists all published communities, 20 per page (`?page=N`).
- `/communities/<slug>` shows one community as a Space/channel tree with inline call participants and a sidebar for community details and current voice activity. Slugs use the first public alias, then the Space name, with a stable short token otherwise.
- `/rooms` lists published standalone public rooms that are not part of any Space, 20 per page. Rooms inside a community appear only on that community page; there is no standalone room detail page.

All pages render only the cached, fresh `publicsite.Snapshot`; disabled, unavailable or stale data fails closed. Activity ranking uses member count; call presence is best-effort display data validated against open MatrixRTC slots, not a ranking signal. Participant join times come from their original active membership and survive membership renewals; public pages show the elapsed call duration and refresh it in the browser. See [Matrix conformance](matrix-conformance.md) for the supported Matrix specifications and MSCs.

## Assistant

Optional, default off; see [`.env.example`](../.env.example) and [`docker-compose.ai.yml`](../docker-compose.ai.yml). It is a local llama.cpp front end, never an authority. Explicit `!butler` commands work without the model. The model is called with native OpenAI-style tool definitions generated from the actor's filtered command view, a concise fixed system prompt, bounded verified context facts and the current message; it returns one tool call (an action, `ask_user` or the deterministic `butler_help` capability summary) or a plain reply. Requests are stateless (no conversation history). The model never supplies a free-form room, Space or target: Butler derives targets from the authenticated source conversation and its own authorized choices, exposes only trusted configured choices, and asks the user only when a choice is genuinely needed. General questions and chat use a conversational reply rather than an action. Commands may resolve only feature-owned targets, and rooms containing a protected account (the local `@conduit` account or `MATRIX_PROTECTED_USERS`) are never visible or actionable. Confirmations are short one-line yes/no questions naming the target and concrete arguments; they are shown only after read-only preflight validation and repeat all checks when confirmed. Additive temporary voice-room creation is the single explicit skip-confirmation action. Chat input is limited to 255 visible characters and visible replies to 512. Tool definitions, the system prompt, verified context and clarification notes are bounded against `AI_CHAT_CONTEXT_TOKENS` (default 20480, matched by llama-server `--ctx-size`) minus `AI_CHAT_MAX_TOKENS` and a template reserve; oversized prompts fail generically and long clarification notes are trimmed before inference. A clarifying question stores one bounded, actor-and-room-scoped note (including compact localpart usernames only) plus an optional structured pending action and its already-known arguments. The next accepted reply receives that one-shot pending context; known arguments are merged only when it continues the same action, and the note expires after five minutes. An accepted reply that expires while queued restores the note unless a newer prompt replaced the slot. A rejected action receives at most one correction turn that names only the model's own rejected action and a safe reason category, then is revalidated before execution. Model requests, including answers to questions, wait in a bounded fair queue behind the single inference worker. Their temporary message shows the queue position and then a thinking state, but no completion percentage because the model cannot know its final output length. Confirmations and target choices bypass model inference. Failures produce one short, generic reply without technical details; requests rejected because the queue is full produce none. Framework rate limits, fair queues and pending limits protect the bot from request floods. See [Architecture](architecture.md) for boundaries and the security model.

## Configuration and deployment

- Config: environment variables in `internal/config/config.go` and [`.env.example`](../.env.example); set `MATRIX_SERVER_NAME` and a stable `MATRIX_CRYPTO_PICKLE_KEY` (never change it after first start). `MATRIX_PROTECTED_USERS` entries must be valid MXIDs. E2EE device IDs are random and stored in `bot_crypto_status`; an existing stored device ID is preserved until the reset row is deleted.
- E2EE reset: stop Butler, delete the `bot_crypto_status/cryptostatus001` row, then start Butler. It deletes stale homeserver devices, clears local Olm/Megolm state, generates a new random device ID, uploads fresh keys and signs the new device with the preserved account cross-signing key. Old encrypted history cannot be recovered; restore a backup if it is needed. A full database reset triggers the same device path but also loses the local cross-signing private seeds; if the homeserver already has Butler cross-signing keys, Butler leaves them untouched and logs a warning instead of overwriting them. Butler automatically bootstraps cross-signing keys on first use, handling simple `m.login.dummy`/`m.login.application_service` UIA flows; if the homeserver requires a password or another interactive UIA flow, E2EE still starts but clients may mark the device as unverified.
- Registration: `make registration`; share the generated YAML, keep its tokens private and preserve tokens on regeneration.
- Compose examples: [`examples/compose/http`](../examples/compose/http) and [`examples/compose/unix`](../examples/compose/unix). Ansible example: [`deploy/ansible`](../deploy/ansible). Reverse-proxy example: [`deploy/Caddyfile`](../deploy/Caddyfile).
- Public directory: set `PUBLIC_DIRECTORY_ENABLED=true`; a Space owner additionally lists or unlists Spaces and rooms with `!butler directory`.
- Retention: `RETENTION_HOURS` (default `24`, range 1–8760) is the default stored in `bot_settings` for the hourly cleanup of terminal inbox, outbox and legacy framework job rows. Environment values seed global settings; afterwards the database is authoritative.
- Back up `data/` and `appservice/registration.yaml` while Butler is stopped. Keep one replica per data volume; run the PocketBase dashboard loopback-only or behind TLS and authentication.
- Health: `GET /healthz`; `butler healthcheck`. Log components: `matrix`, `guard`, `feature.*`, `publicsite`, `avatar`, `assistant`.
- E2EE errors such as `Didn't find olm session to encrypt group session` are expected during first key sharing; verify with the affected device before treating them as failures. Never change `MATRIX_CRYPTO_PICKLE_KEY` or reuse a device ID to resolve key sharing; use the E2EE reset row flow instead.

## Release

`VERSION` uses `YYYY.MM.N`. `.github/workflows/release.yml` creates the tag, GHCR image and GitHub release from the same commit using `scripts/release.sh`; a release is complete only when all three exist for the same source commit. Pushing a changed `VERSION` to `main` or manually dispatching the workflow starts a release. Pin exact versions for deployments, keep only supported recent images, and remember that database downgrades are unsupported — restore a backup instead.
