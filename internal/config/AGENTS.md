# internal/config

Environment bootstrap only: homeserver/appservice endpoint, identity, secrets,
initial policy and limits. PocketBase is authoritative after first start.

- Never log or persist secret values.
- Add a default to `Defaults()` and validation for every new variable; `pb.DefaultSettings` and migrations consume that single source.
- Invalid values must fail fast where practical; do not silently reinterpret.
- Device ID and pickle key are immutable after first start.
- Runtime bot identity comes from the appservice registration
  `sender_localpart` + `MATRIX_SERVER_NAME`. `MATRIX_BOT_LOCALPART` only sets
  the default localpart when generating a registration file.
- Appservice listeners must be `unix://` or plain `http://`; Butler does not
  terminate TLS.
