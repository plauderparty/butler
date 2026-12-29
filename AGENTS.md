# Butler — AI/contributor guide

Single-homeserver Matrix client with PocketBase backend and optional read-only public directory. Features, commands, permissions, running, deploying and releases are documented in [README.md](README.md).

## Invariants

- Never change `MATRIX_DEVICE_ID` or the crypto pickle key after first start.
- Never send plaintext to an encrypted room; use the outbox. Never call `/send` outside the outbox.
- Never advance the Matrix sync token before a batch is processed; update state before publishing events.
- Never edit an applied migration. During development replace the baseline migration and use a fresh database; all PocketBase collections are superuser-only (never expose collection API rules).
- Never let a public page render unverified/private channel content, tokens, device IDs or member identifiers. Only cached `publicsite.Snapshot` reaches templates; active-call participants may only carry sanitized room display names, never Matrix user IDs. Fail closed when unavailable/stale.
- Permissions/security model is defined in [README.md](README.md#permissions); implement it only through `internal/access`, `internal/spaces` and `internal/guard`. Never add configurable permission grants or allowlists. Forced joins live only in `internal/services/forcedjoin`, require Tuwunel's narrow admin join endpoint and never replace verified Space ownership; other homeservers fall back to invitations.
- Features hardcode their required role and use the framework command host; do not add ad-hoc permission or reply code inside a feature.
- Keep the build CGO-free (`CGO_ENABLED=0 -tags goolm`). Appservice only: no password login, refresh tokens, puppets or third-party native code.
- Keep documented contracts true; update docs in the same change as behaviour. Examples must not include real tokens, MXIDs or private room IDs.

## Checks

```bash
gofmt -w $(find . -name '*.go' -not -path './.cache/*')
go vet -tags goolm ./...
go test -tags goolm ./...
go test -race -tags goolm ./...
```

Docker equivalents: `make fmt-check vet test test-race lint vuln build`. Run formatting/vet/tests before submitting.

## Directory contracts

- `cmd/`: repository tooling unless explicitly copied into a Dockerfile build stage. `cmd/devserve` is development-only (`make dev`) and never enters the production runtime image. `watch.go` fingerprints only root-build-affecting files (ignore runtime data, tests, docs, tooling, deploy). Builds delegate to `scripts/build.sh` in their own process group to a temp file; never overwrite the running binary before success or replace it after a failed build. App runs as a child process group; reloads use SIGTERM then SIGKILL after `DEV_RELOAD_TIMEOUT`; container shutdown forwards SIGTERM; second supervisor signal kills immediately. Never require a writable source tree (use configured build/cache dirs). Tests use fake builder + small shell app.
- `scripts/`: operational scripts must be repeatable, quote paths and never print secrets; release behaviour is specified in [README.md](README.md#release). The UI CSS build is separate from the Go build. `dev.sh` owns `make dev` foreground lifecycle: follows active service logs, first signal graceful stop, second signal or `DEV_STOP_TIMEOUT` -> `docker kill`, only stops dev-labelled containers in the Compose project, polls background jobs in its main loop so signals can clean up.
- `deploy/`: examples are not secret sources. Keep dashboard loopback-only or TLS+auth, one replica per data volume, preserve `/healthz` Docker healthcheck. Public website routes are safe to expose; PocketBase dashboard is not. The optional AI compose overlay must not publish the model port, must pin and checksum the downloaded model, and may only replace cached model files after the new file verifies.
- `deploy/ansible/`: example deployment only; keep secrets in inventory/vault, not templates; preserve `/healthz` probe and loopback dashboard default.
- `migrations/`: one clean development baseline; no incremental migrations while in development.
- `internal/`: dependency order `config -> pb -> pbutil`; `config -> matrix -> events -> access/spaces -> feature -> commands/features`; `assistant -> commands/feature`, `services/{forcedjoin,profile,avatar} -> app`. `app` is the composition root wiring startup; product policy belongs in features; `matrix` only provides transport, state, E2EE and queueing; features use `feature.Host` for commands, permissions, storage and lifecycle. Command parameters, target kinds and read/change effects are declared once in `feature.CommandSpec`; the CLI, help, validation and optional assistant schema all consume that declaration. The assistant is an untrusted proposal source only: it never invokes handlers directly, never supplies command syntax and never bypasses the command router's target resolution, role checks, confirmations or canonical replies. Its follow-up context is bounded, room-scoped, in-memory and never a source of authority; model requests must not bypass configured local URL validation, environment proxies or redirects. Features may add chat address triggers through `Host.ChatTrigger`; a trigger only extracts addressed text and must never grant sender eligibility or bypass the fixed role gate.
- `internal/pb/`: PocketBase collection/field contract; keep constants here before referencing a field; schema changes replace the development baseline; collections superuser-only.
- `internal/pbutil/`: second `*sql.DB` handle for mautrix tables in the same PocketBase `data.db`; use WAL/busy timeout and a small pool; close before a PocketBase restore; never open a second database file for Matrix state.
- `internal/config/`: environment bootstrap only; add defaults to `Defaults()` and validation for every variable; optional features default off; never log secrets. Runtime identity comes from appservice registration `sender_localpart` + `MATRIX_SERVER_NAME`.
- `internal/appservice/`: owns registration YAML/validation/generation, Unix-socket/plain-HTTP endpoint and bot client/auth helpers. Never handles TLS (accept only `unix://`/`http://`, reject `https://`); registration file is single runtime identity source and derived `@<sender_localpart>:<MATRIX_SERVER_NAME>` must be in an exclusive namespace or fail fast; authenticate `hs_token` in constant time, validate JSON and ACK idempotently (`sync` mode ACK only; `transactions` dispatch synchronously before ACK; inbox ledger is final idempotency guard, never dispatch same event twice); never log/expose static `as_token`/`hs_token` or put them in health/file output; write registration with mode `0600`; preserve tokens on regeneration; E2EE login uses `m.login.application_service` with immutable configured device ID, re-login with `as_token` on rejected device token, never auto-create a different device.
- `internal/matrix/`: Matrix client, sync/transactions, state cache, E2EE, joins and outbox; no product permission/feature policy. Save sync token only after batch processed; claim every message event in `matrix_inbox` before dispatch; initial-sync history is mirrored as state but never executed; update state before publishing events; never call `/send` directly outside outbox; temporary verification rooms quarantined and suppress automation; encrypted rooms fail closed without E2EE; appservice only.
- `internal/events/`: bounded in-memory event bus; publishing never blocks `/sync` (full queue drops with log line); handlers must be idempotent for redelivery and move long work to durable jobs.
- `internal/ui/`: read-only public website driven only by cached `publicsite.Snapshot`; keep in-memory page cache and fail-closed invisibility when snapshot unavailable/stale. `templates/` are `home`, `community`, `status`, `notfound`, `base`; consume only `publicsite.Entry` fields; one community page renders the nested Space tree and channels have no separate pages. English/German routes use `/en/…` and `/de/…`, while unprefixed routes negotiate from `Accept-Language`; `/status` publishes only coarse, safe availability information. `src/` holds generated CSS source: run `make ui-css` on template/class changes; no external CDNs.

## Adding a feature

1. Create `internal/features/<name>/`.
2. Implement `feature.Feature`: `Manifest()` with stable key, description and hardcoded `access.Role`, then `Register(host)`.
3. Register commands with `host.Command(...)`, declaring their parameters, target kinds and whether they read state, change it or are destructive; the framework handles parsing, validation, help, target resolution, permission checks, assistant exposure, outbox replies and DM prompts.
4. Subscribe to normalised events with `host.Subscribe(...)`; register background workers with `host.OnStart(...)`.
5. Use `host.Store()` for target-scoped settings and `host.Spaces()` for verified role/tree queries; never implement another permission check.
6. Add the feature to the compiled list in `internal/app/app.go`.
7. Test denied roles, Space subtree targets, default-off behaviour and failure paths.

## Schema, logo, public pages

- Schema: edit the baseline migration, recreate the local database; do not carry obsolete collections/fields forward.
- Bot logo: replace root `logo.jpg` and ship a new release (embedded in binary; running process keeps current logo until upgrade). Keep valid JPEG within avatar size/dimension limits; root package test validates and Docker build fails if missing. Avatar service stores SHA-256 digest + accepted MXC URI: identical bytes not re-uploaded, changed bytes in new binary replace avatar, invalid embedded image leaves current avatar untouched.
- Public pages: only cached snapshot to templates; rebuild CSS with `make ui-css` when utility classes/templates change.
