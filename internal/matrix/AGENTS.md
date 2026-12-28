# internal/matrix

Owns the Matrix appservice client, sync/transactions, state cache, E2EE,
joins and outbox. No product permission or feature policy belongs here.

## Invariants

- Save the sync token only after a batch is processed.
- Claim every message event in `matrix_inbox` before command dispatch.
- Initial-sync history is mirrored as state but never executed.
- State is updated before events are published.
- Never call `/send` directly outside the outbox.
- Temporary verification rooms are quarantined and suppress automation.
- Encrypted rooms fail closed when E2EE is unavailable.
- Appservice only: no password login, refresh tokens or puppets.
