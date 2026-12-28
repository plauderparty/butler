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
| `make dev` | Production-like stack with live reload and unified logs |
| `make registration`, `make up`, `make logs` | Runtime (`registration` generates/updates appservice YAML) |
| `make backup`, `make restore` | Data |
| `make ui-css` | Rebuild the minified public website CSS |
| `make version-bump`, `make release-check`, `make release-test` | Release |
| `make prune-releases` | Preview release/tag/image retention |

## Live development

`make dev` extends `docker-compose.yml` with `docker-compose.dev.yml`. It uses
the same `.env`, `./data`, port and Compose project as `make up`, and keeps the
same runtime hardening: non-root user, read-only root filesystem, dropped
capabilities, healthcheck and stop grace period. Stop an existing stack with
`make down` before switching to development mode; if the project already has
containers that were not started by `make dev`, the script refuses to take
them over.

The development image contains the Go toolchain and a small supervisor
(`cmd/devserve`). The source tree is mounted read-only; Go caches and the
temporary binary live in named volumes. Saves are debounced, then the
supervisor rebuilds through `scripts/build.sh`, the same compiler definition
used by the production image, and restarts the application inside the same
container. Logs therefore stay connected across a
reload. A failed build leaves the previous process running and prints the
compiler error. If the application exits on its own, it stays stopped until
the next source change.

Go code, migrations, templates and embedded assets are reloaded this way.
Generated CSS is rebuilt when `internal/ui/assets/css/site.css` changes;
editing `internal/ui/src/styles.css` still requires `make ui-css` first.
Changes to `.env`, Compose files, the Dockerfile or the supervisor itself
require restarting `make dev`. Migrations run on the restarted process just as
they do in production, against the same `./data` directory.

While running, the script follows the logs of every active service in the
stack, including optional profiles such as `COMPOSE_PROFILES=tls`. The first
Ctrl+C starts a graceful stop and keeps the logs visible. A second Ctrl+C, or
the timeout, kills any containers that are still running. The default timeout
is 30 seconds; override it with `DEV_STOP_TIMEOUT` (for example,
`make dev DEV_STOP_TIMEOUT=10`). `DEV_LOG_TAIL` controls how many existing log
lines are shown before following (default 100).

## Layout

```
main.go                     CLI wiring (serve, appservice registration, version, migrate, superuser)
cmd/devserve                Development build/watch supervisor (not in production)
internal/app                PocketBase + bot + tools + jobs lifecycle
internal/config             environment parsing and validation
internal/matrix             client, E2EE, sync, state, invites, spaces, outbox
internal/appservice          appservice registration, socket/HTTP endpoint, bot client
internal/events             bounded internal event bus
internal/plugin             plugin contract, host and registry
internal/plugins            compile-time plugin list
plugins/                    compiled-in plugins (example: voicedirectory)
internal/directory          public directory cache and visibility
internal/ui                 server-rendered public website, templates, assets
internal/perms              resolver and role model
internal/tools              registry, limiter, built-ins, scoped overrides
internal/jobs               scheduled job runner
internal/schedule           cron validation and next-run calculation
internal/httpapi            health/status/simulator/invite API
internal/pb                 collection and field constants, settings helpers
internal/pbutil             second connection to data.db
migrations/                 PocketBase Go migrations and seeds
```

Every package/folder has an `AGENTS.md` with its contracts and gotchas. Read
the nearest one before changing code.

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

## Adding a plugin

See [PLUGINS.md](PLUGINS.md). The short version:

1. Create `plugins/<name>/plugin.go`.
2. Implement `Manifest` and `Register`; use `host.RegisterTool`,
   `host.Subscribe` and `host.RegisterPage`.
3. Append the constructor to `internal/plugins/all.go`.
4. Add tests for enable/scope gating and public-page privacy.
5. Rebuild CSS only if you add new utility classes.

Plugins are trusted compiled-in code. Public pages are read-only and may use
only public directory/status data.

## Public website CSS

The site reuses the Plauder.Party website styles (Poppins, colors, Tailwind
theme) and is rendered server-side. `internal/ui/src/styles.css` is the source;
`internal/ui/assets/css/site.css` is the committed minified output. Rebuild:

```bash
make ui-css
```

The generator needs Node/npm once; it installs Tailwind into `.cache/ui-node`
and writes the minified file. Commit both the source change and the output.
Do not add a second frontend.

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
- Matrix behaviour is best tested against a real homeserver (Tuwunel/Synapse)
  because E2EE and `/sync`/appservice semantics are hard to fake. Use a
  dedicated appservice registration and device; never reuse production keys.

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
- Bump `VERSION` with `make version-bump` and include it in the release PR.
- `make release-check` performs local checks; `make release-test` tests the
  version helpers.
- Pushing the version change to `main` publishes the tag, verified
  `linux/amd64` image and GitHub release without rerunning tests. A failed run
  can be resumed with a manual dispatch of the release workflow from `main`. See
  [RELEASING.md](RELEASING.md) for state, retention and conflict rules.
