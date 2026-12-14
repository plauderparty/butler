# internal/pb

PocketBase collection/field contract. Add constants here before referencing a
new field. Keep `bot_settings` a singleton; `DefaultSettings` maps `config.Defaults()`
into the schema and `Validate` checks persisted values.

`matrix_users`, `matrix_rooms`, `space_children`, `room_members` are mirrors;
they are not the source of live Matrix state. `directory_overrides` is an
admin/owner visibility override, not a replacement for Matrix public listing.
