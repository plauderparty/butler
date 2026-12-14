# migrations/

PocketBase Go migrations. Never edit an applied migration. Add a new
timestamped file and register it with `m.Register(up, down, "file.go")`.

- Use `createCollection` for merge/idempotent schema changes and `addField`
  for additive fields.
- Collections are superuser-only; no API rules.
- Add unique indexes for natural keys.
- Seeds must be safe on a fresh DB and must not overwrite operator choices on
  upgrade.
- Update `migrations_test.go` when adding a collection.
