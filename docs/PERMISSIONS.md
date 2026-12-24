# Permissions

Permissions are enforced in Go. PocketBase collection API rules are
superuser-only; the dashboard is an admin surface, not a user portal.

## Data model

### `permission_groups`

| Field | Meaning |
|---|---|
| `name`, `slug` | Display name and stable identifier |
| `priority` | Informational ordering, also used for grant tie-breaks |
| `is_system` | Set for the four seeded groups |
| `enabled` | Disabled groups grant nothing, including their role implication |

Seeded groups: `owner`, `admin`, `moderator`, `everyone`.

### `permission_group_members`

| Field | Meaning |
|---|---|
| `group` | Relation to a group |
| `subject_type` | `user`, `room`, `space`, `everyone` |
| `subject_id` | MXID, room ID or space ID (empty for `everyone`) |
| `expires_at` | Optional expiry |

A `room` subject means "commands in this room", not "every user in the
room". A `space` subject applies to every room the bot knows to be inside that
space.

### `permission_grants`

| Field | Meaning |
|---|---|
| `group` | Relation to a group |
| `tool` | Tool key or `*` |
| `actions` | JSON array: `invoke`, `configure`, `*` |
| `effect` | `allow` or `deny` |
| `scope_type` | `global`, `space`, `room`, `user` |
| `scope_id` | The matching ID for the scope |
| `conditions` | JSON object, see below |
| `priority` | Tie-break inside the same specificity |
| `enabled` | Disabled grants are ignored |

### `tools`

The registry owns behaviour metadata; the record owns authorisation:
`enabled`, `dm_allowed`, `room_allowed`, `space_allowed`, `thread_allowed`,
`call_allowed`, `min_power_level`, `default_policy`, `required_groups`,
`cooldown_seconds`, `rate_limit`, `plugin`.

### `tool_scopes`

Per-scope overrides: `enabled`, `cooldown_seconds`, `rate_limit`,
`default_policy`, `min_power_level`. The most specific matching scope wins
(`user` > `room` > `space` > `global`). A room admin can therefore lower a
tool's rate limit or disable it in their own room without changing the global
tool row.

### `plugins` and `plugin_scopes`

Plugin enablement and event/page scope. Public pages have no user permission;
they are visible only when the plugin is enabled. Plugin tools still use the
normal grant model.

`required_groups` is the "apply these groups to this tool" switch. When it is
non-empty, only grants from those group slugs count, and implicit roles count
as membership of their own group.

## Roles

Roles are implicit and hierarchical:

```
owner  ⊃ admin  ⊃ moderator  ⊃ everyone
```

| Role | Condition |
|---|---|
| `owner` | MXID in `OWNER_MXIDS` **or** member of the `owner` group |
| `admin` | owner, or room power level ≥ `admin_power_level` (default 100), or member of the `admin` group |
| `moderator` | admin, or room power level ≥ `moderator_power_level` (default 50), or member of the `moderator` group |
| `everyone` | always |

Because roles count as group membership, the seeded grants on `admin` and
`moderator` work for room staff without any manual rows.

## Target authority

Grant resolution answers "may this actor use this tool here?". It is not
enough for actions that modify another room or space. Those tools must call
`targetRoomAdmin`/`targetSpaceAdmin` and check the actor's power in the
target. In particular:

- `!invite accept|deny` checks authority in the invited room/space.
- `!leave` and `!space leave` check authority in the target.
- `!join` to an unknown room is owner-only; room admins invite the bot instead.
- `!directory hide|show` checks the target space/room.
- A room admin in room A cannot affect room B even if the grant is global.

Invite handling adds a strict target-authority gate that ownership, policy,
allowlists and manual approval cannot waive: the inviter must be a current
room/Space administrator. Known non-administrators are rejected without
joining. If stripped state does not expose authority, Butler joins
temporarily, quarantines all room automation, verifies live membership and
power levels, and leaves immediately on failure. Failed `(room, inviter)`
pairs get an in-memory one-hour cooldown. DMs have no room-administrator role
and remain governed by the DM policy. After any accepted invite-driven join,
the bot re-checks live authority and membership and leaves if verification
fails.

Space enrollment uses Tuwunel's server-admin forced-join capability, but that
capability never replaces target-room authority. Butler must be joined to a
target room, and for invite-only rooms must hold invite permission. Enrollment
is activated only by a verified invitation to a Space itself, never by a room
invite or child-list entry.

## Resolution

For an invocation, the resolver:

1. Rejects disabled tools and context mismatches (DM/room/space/thread/call).
2. Rejects when `min_power_level` is not met.
3. Computes the role set.
4. Collects group slugs: implicit roles, explicit memberships matching the
   user, the room, any containing space, or `everyone`.
5. Applies `required_groups` as a filter.
6. Collects enabled grants for the tool and for the `*` wildcard together,
   whose group and action match and whose scope and conditions match. A
   user-scoped wildcard deny therefore beats a global exact allow.
7. Sorts by scope specificity (`user` 4 > `room` 3 > `space` 2 > `global` 1),
   then priority.
8. Within the highest specificity that matched, **any deny wins**; otherwise
   the invocation is allowed.
9. If nothing matched, `default_policy` decides.

Group/grants snapshots are cached for 20 seconds and invalidated immediately
when the dashboard changes a group, grant, scope or tool.

## Conditions

```json
{
  "min_power_level": 50,
  "require_dm": false,
  "require_call": false,
  "require_joined": true,
  "require_encrypted": false,
  "room_types": ["room", "dm"],
  "spaces": ["!space:example.org"],
  "time": {
    "start": "09:00",
    "end": "17:00",
    "days": ["mon", "tue", "wed", "thu", "fri"],
    "tz": "Europe/Berlin"
  }
}
```

`time` supports windows crossing midnight (`22:00`–`06:00`).

## Examples

### Only the welcome room may use the announcement tool

1. Create group `welcome-room`.
2. Add member: subject type `room`, subject ID `!welcome:example.org`.
3. Grant `schedule` / `invoke` / allow / scope `global` to that group.
4. Set `tools.schedule.default_policy = deny` (or rely on no other grants).

### Deny one room even though everyone may use `help`

1. Create group `no-help-here`.
2. Member: room `!private:example.org`.
3. Grant `help` / `invoke` / **deny** / scope `global`.

Both grants are global; deny wins at equal specificity.

### Moderators anywhere, admins only in one space

- Grant `note`, `warn` to `moderator`, global.
- Grant `schedule` to `admin` with scope `space` and the space ID. A room
  admin outside that space gets no grant, despite having the admin role.

### A tool restricted to two groups

Set `tools.schedule.required_groups = ["admin", "event-team"]`. Only grants
from those groups are considered.

## Debugging

- `!whoami` shows roles, matched groups, room type and power level.
- `!audit` shows recent allow/deny decisions with reasons.
- `POST /api/butler/permissions/simulate` (superuser) accepts
  `{"actor","room_id","tool","room_type","is_dm","is_call","actor_power_level"}`
  and returns the decision, including `roles`, `groups`, `rule`, `scope` and
  `specificity`.
