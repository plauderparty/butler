# internal/config

Environment bootstrap only. Add defaults to `Defaults()` and validation for
every variable. Optional features default to off. Never log secrets. Device ID
and pickle key are immutable after first start. Runtime identity comes from the
appservice registration sender_localpart + `MATRIX_SERVER_NAME`.
