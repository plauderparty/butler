# Public directory

The public website is a read-only directory. It never requires a login and
never renders private room state.

## Source of truth

Butler fetches the homeserver's paginated client-server public room directory
(`GET /_matrix/client/v3/publicRooms`). A room is eligible only when:

1. It is returned by `/publicRooms`,
2. its `join_rule` is `public`,
3. it is on the bot's homeserver (unless `DIRECTORY_INCLUDE_REMOTE=true`), and
4. its space/room visibility override is not hidden.

`restricted`, `knock` and `invite` rooms are hidden by default. If any of the
above is unknown, the entry is hidden. `DIRECTORY_ENABLED=false` hides the
whole directory. This is the **fail-closed** contract.

Matrix directory visibility is not a state event. Butler therefore polls
`/publicRooms` on a configurable interval (default 120s) and marks the cache
stale after `DIRECTORY_STALE_SECONDS` (default 600s). A failed or stale refresh
replaces the published snapshot with an unavailable one; no unverified entry is
served while the page cache expires.

State events (`m.room.join_rules`, name, alias, space child, tombstone) trigger
an immediate refresh. PocketBase override changes trigger a refresh through a
record hook. The website also invalidates its rendered-page cache.

## Overrides

`directory_overrides` lets an authorised admin hide a room/space or opt in to
member names.

| Field | Meaning |
|---|---|
| `subject_type` | `space` or `room` |
| `subject_id` | room ID |
| `hidden` | hide regardless of Matrix public listing |
| `show_members` | show joined display names on the public page |
| `updated_by` | actor who last changed it |

A hidden space hides its children on the website, including children known
through `space_children` but not present in the fetched hierarchy.

## Commands

- `!directory status` — explain the current listing.
- `!directory hide [room]` — hide current/target; requires target admin.
- `!directory show [room]` — re-enable only if Matrix still says public.
- `!directory show-members on|off [room]` — opt in to names.
- `!directory refresh` — queue a refresh.

Authority is checked in the target space/room, not where the command was typed.
A room admin cannot hide an unrelated room. A space admin can hide the space;
hiding a child room still requires room-admin power.

## Pages

- `/` — Butler status, communities, standalone public rooms.
- `/c/{slug}` — public space, public children, optional member list.
- `/r/{slug}` — public room, optional member list.
- `/plugins/{plugin}/{page}` — public plugin pages.

Slugs are stable hashes of room IDs. Links use `matrix.to`.

## Caching

- Directory snapshot refresh: `DIRECTORY_REFRESH_SECONDS`.
- Stale cutoff: `DIRECTORY_STALE_SECONDS`.
- Rendered HTML page cache: 10 seconds, in memory, ETag + `Cache-Control`.
- Assets: one day.
- At most 50 public spaces are walked per refresh; hierarchy failures hide
  channels rather than guessing.
- `DIRECTORY_MAX_ENTRIES` caps the public room set.

## Privacy

- Member names are off unless `show_members` is enabled for that room/space or
  `DIRECTORY_SHOW_MEMBER_NAMES=true` globally. Enabling it on a space also
  opts its public child rooms in to member names; an explicit child override
  still wins.
- Counts come from the public directory or the bot's member cache.
- No device IDs, fingerprints, MXIDs of bot users, auth errors or outbox data
  are rendered publicly.
- Plugin pages receive only the public directory reader and public status.
- If a plugin cannot prove public visibility, it must hide the entry.
