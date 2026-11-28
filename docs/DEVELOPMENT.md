# Development

## Prerequisites

Only Docker, Make, Git and tar. Every Go command runs in
`golang:1.27.4-alpine3.23` with `CGO_ENABLED=0` and `-tags goolm`; caches live
in the gitignored `.cache/`.

## Targets

| Target | Action |
|---|---|
| `make` | Help |
| `make build` | Container image |
| `make build-bin` | `bin/butler` |
| `make test` | Unit tests |
| `make test-race` | Race detector (CGO container) |
| `make vet`, `make fmt`, `make fmt-check`, `make lint` | Static checks |
| `make vuln` | govulncheck |
| `make deps-check` | Read-only update report |
| `make deps-update` | Ordered update and verification |
| `make login`, `make up`, `make logs`, `make shell` | Runtime |
| `make backup`, `make restore` | Data |
| `make version-bump`, `make release-check` | Release |

## Layout

```
main.go                     CLI wiring (serve, login, version, migrate, superuser)
internal/app                PocketBase + bot + tools + jobs lifecycle
internal/config             environment parsing and validation
internal/matrix             client, E2EE, sync, state, invites, spaces, outbox
internal/perms              resolver and role model
internal/tools              registry, limiter, built-ins
internal/jobs               scheduled job runner
internal/schedule           cron validation and next-run calculation
internal/httpapi            health/status/simulator/invite API
internal/pb                 collection and field constants, settings helpers
internal/pbutil             second connection to data.db
migrations/                 PocketBase Go migrations and seeds
```

## Adding a tool

See [TOOLS.md](TOOLS.md). The short version:

1. Implement `Tool` in `internal/tools/builtin_<name>.go` using `newMeta` and
   `baseTool`.
2. Append the constructor to `Builtins()`.
3. Use `inv.Bot.App()` for PocketBase access, `perms` for anything
   permission-sensitive, and return a `Result`.
4. Run `make test vet lint`.

Built-in metadata is code-owned. `SyncBuiltins` creates missing tool rows and
updates name/description/category/commands/version, but never overwrites
`enabled`, policies, scopes, `required_groups` or limits, so dashboard changes
survive upgrades.

## Schema changes

Add a new file to `migrations/` with a timestamp prefix and call
`migrations.Register(up, down, "filename.go")`. Never edit an applied
migration. Use `pb` constants for names and fields.

Rules:

- Collections are superuser-only (no API rules).
- Add unique indexes for natural keys (`room_id`, `event_id`, `slug`, `key`).
- Keep `bot_settings` a singleton (`bsettings000001`).
- Seeds must be safe on a fresh database and must not depend on runtime env
  except for intentional defaults.

## Testing

- Unit tests cover config parsing, the permission resolver, the limiter and
  cron calculation.
- Migration tests bootstrap PocketBase with `pb_data` in a temp directory and
  run `RunAllMigrations`.
- Matrix behaviour is best tested against a real homeserver (Synapse) because
  E2EE and `/sync` semantics are hard to fake. Use a dedicated account and
  device; never reuse production keys.

## Dependency updates

`make deps-update`:

1. Verifies `versions.env` against `go.mod` and the Docker image tags.
2. `go get -u ./...`, `go mod tidy`, `go mod verify`.
3. Format, vet, tests, vulnerability scan, container build.

Review the diff. PocketBase and mautrix are pinned deliberately; a major bump
of either needs a manual migration and E2EE smoke test. GitHub Actions
versions are updated by Dependabot, not rewritten silently.

## Commits and releases

- Keep commits focused and messages imperative.
- Bump `VERSION` with `make version-bump` when you want a release.
- `make release-check` validates the version and tag state.
- Push to `main`: CI runs, then the release workflow builds the image and
  creates the tag/release if the version tag does not exist yet.
