# State and data policy

Matrix is the source of truth for rooms, Spaces, membership, power levels,
aliases, hierarchy, call presence and other facts about the current world.
PocketBase stores **intent** and **unfinished obligations**, never a durable
copy of those observations.

This rule is normative. Read it before adding a collection, a feature document,
a cached field or an in-memory map that survives more than one operation.

## Allowed durable state

Persist a value only when losing it on restart would lose something Butler
cannot reconstruct:

- **Explicit intent:** settings, channel policies and user choices that cannot
  be derived from Matrix, such as which Space a user enabled or where a feature
  should place new rooms.
- **Protocol position and identity:** sync cursors, sync filters, the E2EE
  device identity, cryptographic keys and cross-signing secrets.
- **Unfinished obligations:** encrypted or otherwise processed messages not yet
  delivered, messages awaiting one of Butler's own follow-up actions, events
  claimed for processing, and jobs with committed external effects.
- **Ownership claims that are themselves a commitment:** for example the fact
  that Butler, not an independent invite, joined a room and therefore may leave
  it when the owning Space stops following it. Keep only the claim and live
  identifiers; resolve names and permissions from Matrix.

Every obligation needs a terminal state that deletes it. Do not turn completion
records, sent messages, finished jobs or processed events into an audit log.
Retention is only a safety bound for rows that could not be settled, not a
reason to keep successful history.

## Forbidden durable state

Do not persist any of the following in PocketBase, feature documents, JSON
settings or a file cache:

- Room or Space metadata, aliases, topics, avatars, join rules or encryption
  state.
- Member lists, display names, power levels or room counts.
- Current Space parents, children or other discovered hierarchy.
- Tombstones, deleted rooms, former aliases or a last-known room listing.
- Live call participants, RTC slots or presence.
- Ownership registries and timers whose authority is current room state.
- Copies of Matrix account data when Matrix sync can supply it again.

These values are projections. A missing, deleted or inaccessible room must
disappear when the homeserver says it is gone; it must not be resurrected from
Butler's database.

## Runtime projections and caches

The Matrix adapter may keep an in-memory projection of current rooms and
membership for the lifetime of one process. Build it from the homeserver after
connect (including a full metadata read for joined rooms), update it from sync
events and discard it on shutdown. It is never loaded from PocketBase.

- `Info`, `Members`, `Participants` and similar cached reads are convenient
  snapshots, not authority. Consumers must require a fresh projection before
  making a decision when freshness matters.
- Commands, confirmations and permission checks resolve the target and current
  power levels from Matrix at the point of decision. A warm cache may select
  candidates, but it cannot authorize an action.
- A room Butler has left or been banned from is removed from the projection.
  Stale metadata is hidden or retried from Matrix, never served as current.
- Process-local locks may serialize operations, but they do not make a cached
  permission durable or authoritative.

### Frontend room cache

The public frontend may serve room listings and details from one shared,
process-local `publicsite.Snapshot`. Its default refresh interval and maximum
age are **60 seconds**. Requests read the published snapshot and do not query
Matrix per request or per visitor.

- Only one refresh runs at a time; concurrent callers coalesce.
- An expired snapshot is not served. Until a successful replacement is
  published, pages fail closed as unavailable.
- Sync notifications may trigger an earlier replacement so a deletion or rename
  is visible sooner. The one-minute lifetime is the upper bound, not a promise
  that every request blocks a refresh for that long.
- A restart starts without a snapshot and publishes nothing until the first
  successful build.
- This cache contains only the already-filtered public view. Sensitive data,
  identifiers and full Matrix room objects never enter it.

### Feature-owned temporary resources

A temporary room may carry a namespaced Matrix state marker describing its
owner, destination and purpose. That marker is current room state and vanishes
with the room. Rediscover managed rooms by reading markers from the room
projection after startup. Timers, invite budgets and "closing" flags may live in
memory; a restart resets their grace period rather than preserving stale
timers.

## Decision test

Before persisting a value, ask what is lost if the process restarts without it:

1. If the answer is only a lookup, an optimization, a display value, a cached
   permission or a discovered relationship: **keep it in memory or query Matrix
   when needed**.
2. If the answer is a user preference that cannot be inferred, a cryptographic
   capability, an undelivered message or a committed side effect: **persist the
   minimum needed and delete it when settled**.
3. If a saved value names a room, Space, user or event, treat it as an
   unresolved reference. Resolve it live on every use. If it is gone, report it
   as unavailable and remove the reference when that intent is no longer
   useful. Never recreate the object from the reference.

## Review checklist

- Does this new field describe what Matrix currently contains? Move it to the
  in-memory projection instead.
- Does this feature document survive a deleted room or a revoked permission?
  Replace it with current-state lookup or a room-state marker.
- Does a successful operation delete its temporary row? Add settlement cleanup
  if not.
- Can a read, preflight or confirmation proceed using only cached authority?
  Add a live check at the decision boundary.
- Does a public page query Matrix or hold a snapshot past its freshness bound?
  Use the shared snapshot and fail closed.
