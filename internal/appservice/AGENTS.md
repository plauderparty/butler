# internal/appservice

Owns the Matrix appservice registration YAML, validation/generation, the
Unix-socket/plain-HTTP appservice endpoint and the bot client/auth helpers.

## Invariants

- Butler never handles TLS for the appservice endpoint; accept only `unix://`
  or `http://` listeners and reject `https://` listen/registration URLs.
- The registration `sender_localpart`, exclusive users namespace and configured
  bot MXID must all describe the same identity; fail fast on mismatch.
- The transaction endpoint authenticates with `hs_token` in constant time,
  validates JSON and acknowledges idempotently. Phase 1 does not dispatch
  transaction events because `/sync` is authoritative; never feed the same
  event twice.
- Static `as_token`/`hs_token` are secrets: never log or expose them in health
  or generated file output. Registration files are written with mode `0600`.
- Preserve existing tokens when regenerating a registration so changing a
  localpart or URL does not rotate the homeserver secrets.
- E2EE device login uses `m.login.application_service` and the immutable
  configured device ID; re-login with `as_token` on rejected device tokens,
  never auto-create a different device.
