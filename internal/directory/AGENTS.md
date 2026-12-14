# internal/directory

Public directory service and fail-closed visibility cache.

## Rules

- Source: the homeserver's paginated `/publicRooms` directory.
- Only list rooms with `join_rule=public`. Restricted/knock/invite rooms are
  hidden unless a future explicit policy opts in.
- A room/space must be in `/publicRooms`; otherwise hidden.
- A hidden override wins. A hidden space hides its children, including known
  `space_children` edges.
- If a refresh fails, replace the snapshot with an unavailable one. Never keep
  serving unverified entries.
- Fetch hierarchy only for public spaces, cap the work, and cache the snapshot.
- Member names are opt-in and only available for rooms the bot knows.

Do not add a path that lists private rooms "just in case". Add tests for
visibility changes and stale/failed refreshes.
