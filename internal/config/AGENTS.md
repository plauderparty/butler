# internal/config

Environment bootstrap only: homeserver/login, secrets, initial policy and
limits. PocketBase is authoritative after first start.

- Never log or persist secret values.
- Add a default to `Defaults()` and validation for every new variable; `pb.DefaultSettings` and migrations consume that single source.
- Invalid values must fail fast where practical; do not silently reinterpret.
- Device ID and pickle key are immutable after first start.
