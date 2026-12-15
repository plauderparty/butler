# internal/matrix

Owns the Matrix client, sync loop, state cache, invites, spaces, E2EE and
outbox. Read `docs/ARCHITECTURE.md` before changing sync or state.

## Invariants

- The sync token is saved only after a batch is processed.
- Every message is claimed in `matrix_inbox` before execution.
- Initial-sync history is mirrored as state but never executed as commands.
- State is updated before events are published.
- Tool/plugin code never calls `/send` directly; use the outbox.
- Invite authority is evaluated from stripped state; unknown authority is
  manual, not trusted. Only room/space admins and a claiming plugin/core
  feature may auto-join.
- `IsEncrypted` must fail closed.
- Matrix traffic uses `matrixauth.Manager` through the HTTP transport. Never
  add password login or token refresh logic to the sync/outbox loops.

## Extending

Add state handling in `state.go`, publish a stable `events.Kind` in
`events.go`, and add a regression test against the fake sync server. Do not
add appservice or double-puppeting paths.
