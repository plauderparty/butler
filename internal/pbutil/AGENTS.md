# internal/pbutil

Second `*sql.DB` handle for mautrix tables in the same PocketBase `data.db`.
Use WAL/busy timeout and a small pool. Close it before a PocketBase restore.
Never open a second database file for Matrix state.
