# Architecture

## Scope decisions

| Decision | Reason |
|---|---|
| Normal Matrix client (`/sync`) | No homeserver admin access is required, no public endpoint, no appservice registration. |
| No double puppeting | Not needed for a butler; removing it removes per-user token storage and per-puppet crypto. |
| One homeserver per installation | The bot has one identity and one set of policies. |
| One PocketBase database | PocketBase's `VACUUM INTO` backup then covers configuration *and* E2EE state. |
| `goolm` + `modernc.org/sqlite` | Pure-Go crypto and SQLite; `CGO_ENABLED=0` and trivial multi-arch builds. |
| Public site is read-only and unauthenticated | The published directory is public by definition; admin actions stay in Matrix or the dashboard. |

## Authentication

`make login` uses the homeserver's native OAuth/OIDC metadata, Matrix SSO or
password flow. The verified access and refresh tokens are sealed and stored
with the rest of the bot state in `data.db`; passwords are never stored. A
single `internal/matrixauth.Manager` serves every Matrix request, refreshes
tokens before expiry, retries a rejected request once and serializes rotating
refresh-token writes with a revision compare-and-swap. The HTTP service can
start without a session and adopts a login written by the CLI without a
restart. The stored homeserver, MXID and device ID are immutable so renewals
and re-authentication never detach the E2EE device.

## Process layout

Everything runs in one process:

- PocketBase serves the dashboard, REST API, cron and backup endpoints.
- The compiled-in plugin host and the public website run in the same process.
- A second `*sql.DB` connection opens the **same** `pb_data/data.db` for
  mautrix. It uses the same `modernc.org/sqlite` driver and pragmas
  (`WAL`, `busy_timeout=10000`, `foreign_keys=ON`, `_txlock=immediate`) with a
  small pool to limit write contention.
- mautrix creates its own `mx_*` and `crypto_*` tables. PocketBase ignores
  foreign tables and mautrix ignores PocketBase tables, so the two schemas
  coexist without migrations fighting.

`cryptohelper.NewCryptoHelper(client, pickleKey, *dbutil.Database)` receives
our handle, so `sqlstatestore` and `SQLCryptoStore` store everything in
`data.db`. The litestream/mattn import in `cryptohelper` has a `!cgo` stub, so
the binary builds without CGO and never uses the mattn driver.

## Event flow

```
/sync ──► DefaultSyncer ──► cryptohelper (to-device, device lists, OTK)
                │                     │
                │                     └── decrypts m.room.encrypted and
                │                         re-dispatches the plaintext event
                ▼
        Bot.handleEvent
          1. state events  → in-memory cache + PocketBase mirror
          2. invites       → matrix_invites + authority/claim policy
          3. messages      → inbox ledger → tool registry
          4. every event   → internal event bus (bounded, async)
                                   │
                                   ├── plugin subscriptions (enable/scope gated)
                                   └── directory invalidation
                                   │
                            permission resolver
                                   │
                              tool execution
                                   │
                                   ▼
                              bot_outbox ──► /send (encrypted if needed)

        public website ──► directory snapshot (matrix /publicRooms, cached)
                       └── rendered HTML cache (10s, in-memory, ETag)
```

### Initial sync

The first `/sync` returns recent history. State is always mirrored, but
messages are not executed as commands (`SyncTokenContextKey == ""`), so
restarting never replays old commands.

### Idempotency

Every message event is claimed in `matrix_inbox` by unique `event_id` before
the tool runs. The sync loop is a small replacement for mautrix's default
loop: it saves `next_batch` **after** a batch has been processed, so a crash
replays the batch and the ledger prevents a command from running twice. If a
claim fails, the batch is retried instead of advancing the token.
`event_id` is the natural key; the raw event is kept for diagnostics until
retention removes it.

### State mirror

`internal/matrix/state.go` folds `m.room.create`, name, topic, alias,
encryption, join rules, power levels, members, space children, space parents
and tombstones into a `RoomInfo` cache and the `matrix_rooms` collection.
Permissions read the cache, not the network. The cache is loaded from
PocketBase at startup, so permissions are correct before `/sync` finishes.

Member rows are written by a batching worker (`room_members`) because an
initial sync can contain tens of thousands of membership events.

### Internal events and plugins

Events are normalised into `internal/events` and published after state is
applied and after a message is claimed in the inbox. The bus is bounded and
asynchronous: a full queue drops deliveries with a log line instead of
blocking `/sync`. Plugins are compiled-in modules registered in
`internal/plugins/all.go`. They can register tools, subscribe to events and
add public pages. Enable and scope gates are checked at delivery/request time,
so an admin can disable a plugin without rebuilding the image. Plugin code is
trusted; public pages receive only the public directory and public status.

### Public directory

The website reads a cached snapshot built from the homeserver's paginated
`/publicRooms` directory. Only locally published rooms with
`join_rule=public` are eligible. Restricted/knock/invite rooms are hidden.
Hidden overrides win; a hidden space hides its children; stale or failed
refreshes replace the snapshot with an unavailable one so nothing unverified
is listed. State events trigger a refresh, and directory visibility (which is
not a Matrix state event) is polled on a configurable interval. See
[DIRECTORY.md](DIRECTORY.md).

### Outgoing messages

Tools never call `/send` directly. They enqueue `bot_outbox` rows with a
transaction ID, room, event type and JSON content. A single worker sends in
order, encrypts when the room is encrypted, honours HTTP 429 `retry_after_ms`,
backs off exponentially and dead-letters after 12 attempts with an admin
alert.

If a room is encrypted and E2EE is unavailable, the message is **refused**
rather than sent in plaintext.

## Invites

`m.room.member` invites addressed to the bot create or update
`matrix_invites` and are classified as `space`, `room`, `dm` or `call` from
the stripped state.

| Mode | Behaviour |
|---|---|
| `auto_accept` | Join through the queue |
| `allowlist` | Join if inviter/alias/room matches `auto_join_allowlist`, otherwise reject |
| `manual` | Record `pending`, alert the admin room, wait for approval |
| `deny` | Reject |

The allow and deny lists accept exact values and glob patterns over the
inviter MXID, `*:server`, room alias and room ID. The deny list always wins.
DM policy `deny` overrides the DM mode.

Approval happens in three equivalent ways: `!invite accept|deny`, the
dashboard (change `status` to `accepted`, `denied` or `blocked`), or
`POST /api/butler/invites/decide` with superuser auth. Dashboard decisions
are applied by a 15-second poller that only acts on terminal rows without a
`handled_at` stamp, so bot-driven updates never loop.

## Spaces

When a space invite is accepted:

1. Join the space through the rate-limited queue.
2. Call `/_matrix/client/v3/rooms/{id}/hierarchy` with paging and a depth
   limit.
3. For each child: public/restricted → queue a join; knock → record
   `knocked`; invite-only → record `needs_invite`; unknown → record
   `needs_invite`.
4. Persist every child in `space_children` so progress survives restarts.
5. Walk a sub-space only after its join succeeds (the join worker detects the
   room type via `m.room.create`).
6. New `m.space.child` events of joined spaces are queued automatically.

A direct room invite joins only that room. Rooms inside spaces the bot was
never invited to are never joined. Invite-only children cannot be joined
without an invite; the dashboard shows them as `needs_invite` and a later
invite or join-rule change resolves them.

## Jobs

`bot_jobs` stores one-shot, interval and cron jobs. PocketBase's cron runs the
dispatcher once per minute. A job is leased before execution, its permission
is re-checked against the creator at run time, and delivery goes through the
outbox. Permission loss follows `permission_policy`: `skip`, `notify` or
`run_as_bot`.

Cron expressions are validated and advanced with PocketBase's own cron parser
(`internal/schedule`), so no extra dependency is needed.

## Backup and restore

PocketBase's `CreateBackup` uses `VACUUM INTO`, which includes the mautrix
tables because they live in `data.db`.

- `OnBackupRestore` closes the extra connection before PocketBase swaps the
  data directory.
- PocketBase restores and restarts the process; the bot reconnects and reopens
  the database on the new file.
- `make backup` is an offline alternative: stop the container, tar `./data`,
  start it again. Both are consistent; the offline one is easier to verify.

The backup contains the Olm account, Megolm sessions and the encrypted Matrix login. Treat it as a secret.

## Failure handling

| Failure | Behaviour |
|---|---|
| Network / homeserver down | `/sync` retries with exponential backoff and jitter; outbox keeps rows. |
| Access token rejected | The shared auth manager refreshes once and persists any rotated refresh token before retrying. A rejected refresh grant marks sign-in required, keeps the bot process alive and waits for a new `make login`. |
| Crash mid-batch | The sync token is saved after a successful batch, so events are re-delivered; the inbox ledger makes them idempotent. |
| Rate limiting | Join queue spaces out joins; 429s reschedule using the server's delay. |
| Room upgraded | Tombstone triggers a join of the replacement room when enabled. |
| Bot kicked/banned | Membership is mirrored, jobs targeting the room are re-checked at run time, bans are never retried blindly. |
| Directory refresh fails | The public snapshot is marked unavailable; the website hides unverified entries until the next success. |
| Plugin disabled | Event subscriptions, plugin tools and plugin pages are gated immediately after the PocketBase record changes. |
