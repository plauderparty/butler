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
  manual, not trusted. The `admin` mode accepts only verified room/space
  admins without a plugin claim; other modes retain allowlist/plugin rules.
- `IsEncrypted` must fail closed.
- Matrix traffic uses the appservice bot client with `as_token`; E2EE uses an
  appservice device login (`m.login.application_service`). Never add password
  login, refresh-token logic, or double-puppet/ghost paths to sync/outbox.

## Extending

Add state handling in `state.go`, publish a stable `events.Kind` in
`events.go`, and add a regression test against the fake sync server. Appservice
registration/listener/client construction lives in `internal/appservice`; keep
puppet/ghost bridge logic out of Butler.
