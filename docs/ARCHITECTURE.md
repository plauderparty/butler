# Architecture

Butler runs as one Go process with PocketBase, the Matrix appservice listener,
the Matrix client and the optional public website.

## Layers

- `internal/appservice` — registration source of truth, Unix socket / plain
  HTTP endpoint, hs_token authentication, bot identity and appservice login.
- `internal/matrix` — Matrix client connection, sync/transactions, E2EE,
  state mirror, durable outbox and rate-limited joins. This layer contains no
  product permission policy.
- `internal/access` — fixed role hierarchy and room power mapping.
- `internal/spaces` — reciprocal Space relation verification, contextual role
  resolution and subtree expansion. Channels with a declared parent Space
  derive authority from verified parent Space owners.
- `internal/feature` — compiled-in feature registry, hardcoded role manifests,
  scoped settings store, command and lifecycle hooks.
- `internal/commands` — framework-owned `!butler <feature> <command>` parser,
  target selection, DM prompt, permission check, invocation and outbox reply.
- `internal/guard` — owner-only invite verification and owner/non-owner kick
  handling. Temporary invite joins are quarantined.
- `internal/features/*` — `bot-follow`, `member-follow`, `publicdirectory`.
- `internal/services/*` — modular profile, managed avatar and isolated
  homeserver forced-join capability.
- `internal/publicsite` + `internal/ui` — cached fail-closed public snapshot and
  server-rendered read-only website.

## Event flow

```text
homeserver push/sync ──► appservice auth ──► state mirror + inbox ledger
                                      ├──► normalised event bus ──► features/guard
                                      └──► message command sink ──► !butler router
                                                                       │
                                              target + Owner role check│
                                                                       ▼
                                                             feature handler
                                                                       │
                                                               outbox ──► /send
```

State is updated before events are published. Initial-sync history is never
executed as commands. The inbox ledger makes re-delivered events idempotent.
The sync cursor and filter ID are persisted, and a failed sync batch is retried
without advancing the cursor.

## Permissions

Roles are fixed: Owner (creator or PL 100), Admin (50), Moderator (25), Member.
Features declare their required role in code. There are no configurable grants
or condition tables. Channel authority comes from verified parent Spaces when a
parent is declared; unknown/unverified parents fail closed.

## Space features

All per-Space features default to disabled. An Owner enables them through a
command; a Space target applies to the verified subtree. `bot-follow` tracks
which rooms it joined through the feature so removal/deletion leaves only
managed rooms. `member-follow` uses durable per-user jobs, includes members of
the enabled Space and every verified sub-Space, respects explicit
leaves/bans/kicks, and uses Tuwunel forced joins when available or invitations
otherwise. The effective mode is always reported. Its `join` command (the feature's
default action) joins all eligible members when no user is supplied, or one
specified user across every verified channel/sub-Space under a target Space.
Bare localparts use the bot's homeserver; explicit other servers are preserved
for remote invitations.

## Public directory

The provider is the `directory` feature. The server-wide switch and per-Space
owner opt-in are both required. Public channels are included automatically;
private/invite-only channels require an explicit override tied to the published
parent Space. Failed refreshes or stale snapshots expose nothing. The snapshot
is bounded by `PUBLIC_DIRECTORY_MAX_ENTRIES`. Voice activity is a best-effort
count of unexpired `m.call.member` states.

## Storage

One PocketBase database holds the room/member mirrors, inbox, outbox, feature
settings, member-follow jobs, bot-follow provenance and mautrix E2EE state.
During development the schema is a single baseline migration; obsolete tables
are deleted rather than migrated.
