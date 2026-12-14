# Contributing

1. Open an issue for behaviour changes; security reports go through
   [SECURITY.md](SECURITY.md).
2. Fork, create a topic branch, and keep commits focused.
3. Run the full check suite before pushing:

   ```bash
   make fmt-check vet test lint vuln
   ```

4. Schema changes must be new migrations, never edits to applied ones.
5. New tools must include metadata, a usage error path and at least one test
   where practical.
6. New plugins must use the `plugin.Host`, ship a manifest, gate public data and
   include tests. See `docs/PLUGINS.md`.
7. Public website changes must stay read-only, fail-closed and free of private
   data. See `docs/DIRECTORY.md` and `internal/ui/AGENTS.md`.
8. Do not introduce CGO. The release build is `CGO_ENABLED=0 -tags goolm`.
9. Do not add an appservice or double-puppet code path; those are deliberate
   non-goals.

By contributing you agree that your changes are licensed under GPL-3.0-or-later.
