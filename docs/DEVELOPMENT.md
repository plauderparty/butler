# Development

Check formatting and the full suite with:

```bash
gofmt -w $(find . -name '*.go' -not -path './.cache/*')
go vet -tags goolm ./...
go test -tags goolm ./...
go test -race -tags goolm ./...
```

Docker-backed Make targets are available as `make fmt-check`, `make vet`,
`make test`, `make test-race` and `make lint`. Builds remain CGO-free with
`CGO_ENABLED=0 -tags goolm`.

## Adding a feature

1. Create `internal/features/<name>/`.
2. Implement `feature.Feature`: `Manifest()` with a stable key, description and
   hardcoded `access.Role`, then `Register(host)`.
3. Register commands with `host.Command(...)`; the framework handles parsing,
   target resolution, permission checks, outbox replies and direct-chat prompts.
4. Subscribe to normalised events with `host.Subscribe(...)` and register
   background workers with `host.OnStart(...)`.
5. Use `host.Store()` for target-scoped settings and `host.Spaces()` for
   verified role/tree queries. Never implement another permission check.
6. Add the feature to the compiled list in `internal/app/app.go`.
7. Add tests for denied roles, Space subtree targets, default-off behaviour and
   failure paths.

## Schema changes

There are no incremental migrations while the project is in development. Edit
the baseline migration and recreate the local database. Do not carry obsolete
collections or compatibility fields forward.

## Public pages

The public site is read-only. Only the cached `publicsite.Snapshot` may reach
templates; private channel content, tokens, device IDs and member identifiers
must never be rendered. Rebuild CSS with `make ui-css` when utility classes or
templates change.
