# internal/appservice

Owns the Matrix appservice registration YAML, validation/generation, the
Unix-socket/plain-HTTP appservice endpoint and the bot client/auth helpers.

## Invariants

- Butler never handles TLS for the appservice endpoint; accept only `unix://`
  or `http://` listeners and reject `https://` listen/registration URLs.
- The registration file is the single runtime source for bot identity
  (`sender_localpart`), tokens, namespace and endpoint URL. The derived
  `@<sender_localpart>:<MATRIX_SERVER_NAME>` must be in an exclusive namespace;
  fail fast on mismatch.
- The transaction endpoint authenticates with `hs_token` in constant time,
  validates JSON and acknowledges idempotently. In `sync` mode it only
  acknowledges; in `transactions` mode it dispatches synchronously before ACK.
  Never feed the same event into dispatch twice; the inbox ledger is the final
  idempotency guard.
- Static `as_token`/`hs_token` are secrets: never log or expose them in health
  or generated file output. Registration files are written with mode `0600`.
- Preserve existing tokens when regenerating a registration so changing a
  localpart or URL does not rotate the homeserver secrets.
- E2EE device login uses `m.login.application_service` and the immutable
  configured device ID; re-login with `as_token` on rejected device tokens,
  never auto-create a different device.
