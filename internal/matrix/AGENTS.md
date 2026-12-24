# internal/matrix

Owns the Matrix client, sync loop, state cache, invites, spaces, E2EE and
outbox. Read `docs/ARCHITECTURE.md` before changing sync or state.

## Invariants

- The sync token is saved only after a batch is processed.
- Every message is claimed in `matrix_inbox` before execution.
- Initial-sync history is mirrored as state but never executed as commands.
- State is updated before events are published.
- Tool/plugin code never calls `/send` directly; use the outbox.
- Invite authority must be verified against the target room/space and is never
  waived by ownership, allowlists or manual approval. Unknown authority joins
  under quarantine and leaves immediately on failure; cooldowns are in-memory.
- Space enrollment activates only from a verified Space invite. It uses the
  narrow `AdminJoiner` capability, never generic admin tools, and still requires
  the bot to be joined (and able to invite in private rooms).
- `IsEncrypted` must fail closed.
- Matrix traffic uses the appservice bot client with `as_token`; E2EE uses an
  appservice device login (`m.login.application_service`). Never add password
  login, refresh-token logic, or double-puppet/ghost paths to sync/outbox.

## Extending

Add state handling in `state.go`, publish a stable `events.Kind` in
`events.go`, and add a regression test against the fake sync server. Appservice
registration/listener/client construction lives in `internal/appservice`; keep
puppet/ghost bridge logic out of Butler.
