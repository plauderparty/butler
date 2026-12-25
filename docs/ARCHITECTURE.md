# Architecture

## Scope decisions

| Decision | Reason |
|---|---|
| Appservice bot, no puppets | Replaces interactive account login with a homeserver-approved appservice registration and static tokens. The bot is an appservice-managed virtual user: no password, OAuth/SSO account, or refresh token. No double puppeting or ghost users. |
| Optional server-admin join capability | Space enrollment uses the bot account's existing token with Tuwunel's narrow admin join API. Without server-admin status the rest of Butler works and enrollment does not force joins. |
| Unix socket or plain HTTP endpoint | The homeserver pushes appservice transactions to Butler. Butler does not terminate TLS; use a shared Unix socket or a private container network. Requires homeserver admin access. |
| One homeserver per installation | The bot has one identity and one set of policies. |
| One PocketBase database | PocketBase's `VACUUM INTO` backup then covers configuration *and* E2EE state. |
| `goolm` + `modernc.org/sqlite` | Pure-Go crypto and SQLite; `CGO_ENABLED=0` and trivial multi-arch builds. |
| Public site is read-only and unauthenticated | The published directory is public by definition; admin actions stay in Matrix or the dashboard. |

## Authentication

Butler runs as a Matrix application service using `mautrix/appservice`, not a
puppeting bridge. The homeserver loads an appservice registration YAML that
declares an ID, `as_token`, `hs_token`, `sender_localpart` and an exclusive user
namespace. The runtime bot MXID is derived from the registration
`sender_localpart` + `MATRIX_SERVER_NAME`; `MATRIX_BOT_LOCALPART` only supplies
the default localpart (`butler`) when generating a new registration.

`internal/appservice` loads and validates the registration, listens on
the registration URL (a Unix socket or plain HTTP; never TLS inside
Butler), and authenticates homeserver pushes with `hs_token`. Tuwunel creates
the `sender_localpart` account itself; Butler also verifies registration with
`m.login.application_service` and tolerates an existing account. There is no
interactive login, password, OAuth/SSO flow, refresh token or credential store.
`butler appservice registration` generates/updates the YAML with owner-only
permissions while preserving tokens.

Two event transports are supported (`MATRIX_APPSERVICE_EVENT_MODE`):

- `sync` (default) keeps `/sync` as the authoritative event source. The
  transaction endpoint validates and acknowledges homeserver pushes without
  dispatching them a second time.
- `transactions` processes live room and to-device events synchronously from
  authenticated appservice transactions (no long-poll loop). A single catch-up
  `/sync` on connect hydrates state and replays missed events; the shared
  inbox ledger preserves idempotency and newly joined rooms fetch their state
  explicitly. E2EE transaction mode requires MSC3202/MSC4203 registration flags
  (`receive_ephemeral`, `org.matrix.msc3202`) and homeserver support.

State, sync tokens and E2EE keys live in the shared `data.db`.
When E2EE is enabled, Butler logs in as its appservice device with
`m.login.application_service` using the immutable `MATRIX_DEVICE_ID`; a
rejected device token is replaced automatically with the static `as_token`.
Encrypted rooms are never sent plaintext.

## Process layout

Everything runs in one process:

- PocketBase serves the dashboard, REST API, cron and backup endpoints.
- The appservice HTTP server (Unix socket or plain HTTP) receives homeserver
  transactions and health probes.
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
homeserver appservice push ──► HTTP endpoint (hs_token auth)
   ├─ sync mode: ACK only; /sync remains authoritative
   └─ transactions mode: crypto bookkeeping + bot handler before ACK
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
| `auto_accept` | Join through the queue after target authority is verified |
| `allowlist` | Consider a join if inviter/alias/room matches `auto_join_allowlist`, otherwise reject |
| `admin` | Accept only if the inviter is a verified room/space admin; reject known non-admins. Unknown stripped authority is temporarily joined and verified. No plugin claim or allowlist entry is required. This is the default for room, space and call invites. |
| `manual` | Record `pending`, alert the admin room, wait for approval |
| `deny` | Reject |

Policy, Butler ownership, allowlists and manual approval never waive target
authority for room and Space invites. The inviter must be a current
administrator of the invited room or Space. An inviter whose authority is not
present in stripped state triggers a temporary join; Butler checks live
membership and power levels and immediately leaves on failure. Failed
`(room, inviter)` pairs get an in-memory one-hour cooldown. Room events under
temporary verification are quarantined and never executed. A DM has no room
administrator and keeps its separate policy.

The allow and deny lists accept exact values and glob patterns over the
inviter MXID, `*:server`, room alias and room ID. The deny list always wins.
DM policy `deny` overrides the DM mode; DMs have no room-admin role, so the
default DM mode remains `allowlist` and is never auto-accepted by the `admin`
policy.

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

A verified administrator invitation to a Space also activates Space enrollment
by default. A room invitation never does, even when the room is a known child.
The enrollment worker reconciles the subtree on events, after startup and
hourly. It requires reciprocal `m.space.parent` links, Butler joined to the
target, and Butler holding server-admin capability for Tuwunel's join API plus
invite permission in non-public rooms. Eligible local members are joined to
eligible rooms, including current members at activation and new members or
rooms later. Bans, kicks and leaves are not overridden, and no user is removed
when leaving a Space. See [SPACE_ENROLLMENT.md](SPACE_ENROLLMENT.md).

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

The backup contains the Olm account, Megolm sessions and the appservice E2EE device keys. Treat it as a secret. The registration file with `as_token`/`hs_token` is separate; protect it like a root credential.

## Failure handling

| Failure | Behaviour |
|---|---|
| Network / homeserver down | `/sync` retries with exponential backoff and jitter; outbox keeps rows. |
| Appservice token rejected | The static `as_token` is loaded from the registration. If the device-scoped access token is rejected, Butler automatically re-runs `m.login.application_service` for the same device; if `as_token`/registration is wrong, the connection retries with backoff and health reports the error. |
| Crash mid-batch | The sync token is saved after a successful batch, so events are re-delivered; the inbox ledger makes them idempotent. |
| Rate limiting | Join queue spaces out joins; 429s reschedule using the server's delay. |
| Room upgraded | Tombstone triggers a join of the replacement room when enabled. |
| Bot kicked/banned | Membership is mirrored, jobs targeting the room are re-checked at run time, bans are never retried blindly. |
| Directory refresh fails | The public snapshot is marked unavailable; the website hides unverified entries until the next success. |
| Plugin disabled | Event subscriptions, plugin tools and plugin pages are gated immediately after the PocketBase record changes. |
