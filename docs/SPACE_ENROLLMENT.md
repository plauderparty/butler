# Space enrollment

Space enrollment lets Butler add local users to the rooms under a Space after
a verified Space administrator invites Butler to the **Space itself**. A room
invitation never activates enrollment, even when the room is a child of an
enrolled Space.

## Authority and prerequisites

- The inviter must be a current administrator of the target Space or room.
  Policy, allowlists, Butler ownership and manual approval do not waive this.
- If stripped invite state does not identify the inviter's authority, Butler
  makes a temporary join, reads the live power levels and inviter membership,
  and immediately leaves unless the inviter is a joined administrator.
- Unknown authority is quarantined while joined: events and commands from the
  room are not processed, and no enrollment or plugin automation runs.
- A failed temporary verification sets an in-memory one-hour cooldown keyed by
  `(room, inviter)`. It is not persisted and clears on restart.
- Tuwunel's admin join endpoint requires Butler's account to be a **server
  administrator**. Promote the bot account in Tuwunel's admin room; no second
  token is stored, because its existing Matrix access token then carries the
  admin capability. Butler probes an admin-only endpoint before forced joins.
  Without that capability enrollment discovery is recorded, but no forced
  joins are attempted. No message is sent to the Space or rooms. Removing admin
  status takes effect on the next probe or join request.
- Butler must be joined to a target room. For every non-public room (invite,
  knock, restricted, private or unknown join rule) it must also have invite
  permission there; restricted-room allowlists are not bypassed by server-admin
  force joins. A Space administrator cannot use this feature to bypass the
  target room's administrators.
- Only local users are eligible. A remote user's homeserver owns their
  membership and nothing is sent to them.

## Activation and discovery

An accepted, verified invitation to a Space activates an enabled enrollment
record by default. A later invitation never re-enables a record explicitly
disabled by an administrator. Inviting Butler to a sub-Space activates only
that subtree.

The worker reconciles enabled enrollments:

- immediately after relevant membership, child, join-rule, power-level, parent
  and bot-join events (debounced);
- at startup; and
- hourly as a reconciliation pass.

A target room must be reachable through `m.space.child` and have a reciprocal
`m.space.parent` with a non-empty `via`. When a room is linked from multiple
parents, any valid reciprocal parent is sufficient. Sub-Spaces are walked only
when joined. Incomplete discovery sweeps (depth/room caps or pagination
truncation) never mark existing targets as left.
Public and restricted children are joined through the normal queue; invite-only
children remain `needs_invite` until an administrator invites Butler.
Joined sub-Spaces are targets too, so members of the enrolled Space are added
to the sub-Space and to its descendant rooms. A joined sub-Space is walked even
when Butler cannot add members there, allowing eligible descendants to be
processed independently.

When a target becomes eligible, current local members of the enrolled Space are
queued. Later Space members and newly eligible rooms queue the same work.
Work is unique per `(enrollment, room, user)` and survives restarts. Retries
use exponential backoff; rate-limit responses are honoured.

Forced joins skip users already joined, users with a pending invite, and
permanently skip users currently banned, kicked, knocked or recorded as having
left the room.
Tuwunel may internally emit an invitation before joining an invite-only room;
Butler never waits for it to be accepted. Forced joins never remove a user from
a room, including when a user leaves the Space.

## Storage and operations

- `space_enrollments` stores one policy per enrolled Space.
- `space_enrollment_targets` mirrors discovered rooms and eligibility.
- `space_enrollment_joins` is the durable per-user work and retry ledger.
- Invite verification state uses the existing `matrix_invites` columns:
  `status=pending` with `decided_by=verification` means a temporary join is
  awaiting verification. Acceptance is recorded as `status=accepted` with
  `decided_by=post-join verification`. No parallel verification flags exist.

Administrators can use:

```text
!space autojoin status <space-id>
!space autojoin on|off|scan <space-id>
```

`on` and `off` are target-Space-admin checked. `off` is sticky. The same status
is available to superusers at `GET /api/butler/spaces/enrollment` and
`GET /api/butler/spaces/enrollment?space_id=<id>`.

Logs use the `space_enrollment` component. Info records activations, target and
reconciliation summaries, skipped rooms, capability changes and terminal
failures. Debug records per-user work, skip reasons and retries. Logs never
contain access tokens or message contents.
