<p align="center">
  <img src="docs/assets/logo.jpg" width="160" height="160" alt="Butler logo">
</p>

<h1 align="center">Butler</h1>

<p align="center">
  <strong>The friendly helper for your Matrix community.</strong><br>
  Keeps rooms tidy, brings members together, runs temporary voice rooms and opens public spaces to the world.
</p>

<p align="center">
  <a href="https://github.com/plauderparty/butler/releases/latest"><img src="https://img.shields.io/github/v/release/plauderparty/butler?style=flat-square&label=release" alt="Latest release"></a>
  <a href="https://github.com/plauderparty/butler/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/plauderparty/butler/ci.yml?branch=main&style=flat-square&label=CI" alt="CI status"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/plauderparty/butler?style=flat-square" alt="License"></a>
  <a href="https://github.com/plauderparty/butler/pkgs/container/butler"><img src="https://img.shields.io/badge/container-ghcr.io%2Fplauderparty%2Fbutler-blue?style=flat-square" alt="Container image"></a>
</p>

## What Butler does

Butler is a helpful bot for Matrix communities. It takes care of the everyday chores in a Space, so owners and moderators can spend more time with their members.

- **Keeps your Space in order.** Let Butler follow a Space and it joins new channels and sub-Spaces for you. When a room is removed from the Space, Butler leaves it. If someone other than the owner removes Butler, it comes back.
- **Brings members to the right rooms.** Butler can add the members of a Space and its sub-Spaces to the matching channels, all at once or one person at a time. It respects people who left or were banned, only adds people from your own server, and tells you what it did.
- **Makes room for a quick call.** Members can ask Butler for a temporary voice room. Butler asks whether it should be public or private, treats named invitees as a private room, and makes the room public when no choice is given. Members can invite others and move the room to another part of the community. Butler tidies it away when the call is over or when the owner closes it.
- **Cleans up broken links.** Deleted or replaced rooms can leave dead entries inside a Space. Butler scans for them, shows what it found and removes only the broken links you confirm.
- **Opens a window to the public.** An optional website shows listed public communities, their channels and listed standalone rooms. Visitors can see descriptions, avatars, member counts and who is currently in a voice call. Nothing is listed until an owner chooses to list it in a direct chat with Butler, and hiding a community also hides its sub-Spaces and channels.
- **Lets you ask in plain language.** The optional assistant understands everyday requests. It only offers things the person is allowed to do and asks before changing anything. Normal commands keep working when the assistant is unavailable.
- **Keeps control with the owners.** Owners choose which features are on for a Space and can limit what is available in individual channels. Butler follows your community's rules, never grants extra rights and starts with all optional features switched off.

## Using Butler

Invite Butler to the Space or channel where you want it to help, then say `!butler help` in a channel or in a private chat. All optional features stay off for a newly joined Space or standalone room—including reminders and public directory listings—until an owner enables them in a direct chat with Butler. The public website and the assistant are optional extras that the person running the server can enable.

---

## Install with Docker

For server administrators. These steps use Docker Engine with Compose v2 and a clone of this repository. Keep `.env` and generated registration files private.

### Butler with Tuwunel

`examples/compose/http` runs Butler together with a Tuwunel homeserver over a private network. `examples/compose/unix` does the same with shared Unix sockets.

```bash
git clone https://github.com/plauderparty/butler.git
cd butler/examples/compose/http   # use examples/compose/unix for the socket variant
cp .env.example .env && chmod 600 .env
```

Edit `.env` and `tuwunel.toml`:

- Set `MATRIX_SERVER_NAME` and the matching `server_name` in `tuwunel.toml`.
- Set `MATRIX_CRYPTO_PICKLE_KEY` to the output of `openssl rand -base64 32`.
- Set `OWNER_MXIDS` to your operator account(s), comma-separated.
- Optionally set `PB_SETTINGS_KEY` to 64 random hex characters.
- Set `PUBLIC_DIRECTORY_ENABLED=true` if you want the public website.
- Keep the pinned `BUTLER_VERSION` and `TUWUNEL_VERSION` unless you are deliberately upgrading.

Prepare the host directories as root. These ownership IDs match `.env.example`:

```bash
install -d -m 2770 -o 10001 -g 10000 appservice
install -d -m 0700 -o 10001 -g 10000 data/butler
install -d -m 0700 -o 10002 -g 10000 data/tuwunel

# Unix-socket example only:
install -d -m 2770 -o 10001 -g 10000 run/butler
install -d -m 2770 -o 10002 -g 10000 run/tuwunel
```

Start and check the stack:

```bash
docker compose up -d
docker compose logs registration      # one-shot; should finish successfully
docker compose logs -f butler         # Ctrl-C detaches
curl -fsS http://127.0.0.1:8090/healthz
docker compose exec butler /app/butler superuser upsert admin@example.test 'choose-a-strong-password'
```

- Butler's public site and health check listen on `http://127.0.0.1:8090`; the PocketBase dashboard is at `http://127.0.0.1:8090/_/`.
- Tuwunel's Matrix API listens on `http://127.0.0.1:8008`. Put a TLS reverse proxy in front of it for Matrix clients and federation.
- If the public site is enabled, expose port `8090` through a TLS reverse proxy too. Never expose the dashboard without TLS and authentication.
- The bot address is `@<MATRIX_BOT_LOCALPART>:<MATRIX_SERVER_NAME>` (default `@butler:<your-server>`).

To upgrade, change the pinned image versions in `.env`, then run `docker compose pull && docker compose up -d`. Back up `data/` and `appservice/` first; stop the stack before archiving so the databases are consistent. Database downgrades are unsupported.

### Existing Matrix homeserver

Use the root `docker-compose.yml` when Butler should connect to a homeserver you already run.

```bash
make env                # creates .env and prepares data/ and appservice/
$EDITOR .env            # server name, homeserver URL, appservice URL, pickle key
make registration       # writes appservice/registration.yaml; preserves tokens on rerun
make up                 # builds and starts Butler
```

Set at least `MATRIX_SERVER_NAME`, `MATRIX_HOMESERVER_URL`, `MATRIX_APPSERVICE_URL`, `OWNER_MXIDS` and a new `MATRIX_CRYPTO_PICKLE_KEY`. The registration URL must be plain HTTP or a Unix socket; Butler does not handle TLS itself. Share `appservice/registration.yaml` with your homeserver administrator and make the configured appservice URL reachable from the homeserver — for example `http://butler:2938` on a shared Docker network, or a shared Unix socket. Reload the homeserver after adding or changing the registration.

- `make logs`, `make ps` and `make backup` manage the root stack. Restore with `make restore FILE=backups/butler-<timestamp>.tar.gz`.
- HTTPS and dashboard basic auth for the public site are available with the optional TLS profile: set `BUTLER_DOMAIN`, `BUTLER_DASHBOARD_USER` and `BUTLER_DASHBOARD_PASSWORD_HASH` (generate with `docker run --rm caddy caddy hash-password --plaintext 'secret'`), then run `docker compose --profile tls up -d --build`.
- Optional local assistant: `make up-ai` starts Butler with the private llama.cpp service, downloads the pinned model into a volume and verifies its SHA-256 checksum; `make logs-ai` follows both, `make down-ai` stops both. The model port is never published.

### Keep it healthy

- Never change `MATRIX_CRYPTO_PICKLE_KEY` after first start, and never reuse an E2EE device ID with new keys. Butler generates a random device ID and stores it in `bot_crypto_status`, then self-signs the active device with Butler's account cross-signing key. To recreate the E2EE device, stop Butler, delete the `bot_crypto_status/cryptostatus001` row, and start Butler again; the cross-signing identity is preserved and the new device is signed automatically, while old encrypted history stays unreadable. A full database wipe loses the cross-signing private keys; restore a backup if existing clients must keep trusting Butler's owner identity.
- Keep one Butler container per data volume. Never commit `.env` or `appservice/registration.yaml`; both contain secrets.
- Keep ports bound to `127.0.0.1` and put public endpoints behind TLS. The appservice endpoint stays on a private network or Unix socket.
- Health check: `GET /healthz` or `docker compose exec butler /app/butler healthcheck`.

More detail: [operator reference](docs/reference.md) · [architecture](docs/architecture.md) · [Matrix conformance](docs/matrix-conformance.md) · [contributor guide](AGENTS.md).

---

## Development

Host requirements: Docker Engine with a running daemon, `make`, `git` and `tar`. Go, linters and test toolchains run in the pinned images from `versions.env`; only `make ui-css` needs host `npm`.

```bash
git clone https://github.com/plauderparty/butler.git
cd butler
make env             # .env + writable data/ and appservice/
$EDITOR .env         # configure your development homeserver
make registration    # generate the appservice registration
make down            # make dev refuses to take over non-dev containers
make dev             # live rebuild/reload + unified logs; Ctrl-C stops, twice kills
```

`make dev` watches build inputs, rebuilds in a separate process group and restarts Butler without recreating containers. The data volume and generated registration are kept.

### Checks

```bash
make fmt-check vet test test-race lint vuln build   # full container check
make build-bin                                       # static binary in ./bin/butler
make ui-css                                          # rebuild public site CSS (needs npm)
```

Direct Go equivalents use `CGO_ENABLED=0 -tags goolm`:

```bash
gofmt -w $(find . -name '*.go' -not -path './.cache/*')
go vet -tags goolm ./...
go test -tags goolm ./...
go test -race -tags goolm ./...
```

### Layout

| Path | Contents |
|---|---|
| `internal/matrix` | Matrix transport, E2EE state, sync and outbox |
| `internal/framework` | Feature contracts, permissions, commands, chat boundary, storage and jobs |
| `internal/features` | Bot follow, member follow, voice rooms, reminders, cleanup, channel policies, directory |
| `internal/assistant` | Local model client and untrusted proposal handling |
| `internal/publicsite`, `internal/ui` | Public snapshot, templates and website |
| `internal/app` | Composition root and wiring |
| `cmd/devserve` | Development reload supervisor |
| `migrations` | Baseline PocketBase schema |
| `examples/`, `deploy/` | Compose examples and optional Ansible/Caddy deployment |

The README header uses the 320 px web copy `docs/assets/logo.jpg`; update it together with the embedded root `logo.jpg`.

### Contributor rules

- Keep the build CGO-free and appservice-only. Never send plaintext to encrypted rooms, never call `/send` outside the outbox, and never advance the sync token before a batch is processed.
- Permissions come only from Matrix room power levels resolved by the framework. No allowlists or configurable grants; channel policies may only narrow access. Unverified or private parent links fail closed.
- Features receive only `framework.Host`. Use its rooms, actions, members, settings, documents and jobs APIs; never import transport, PocketBase or services directly.
- All PocketBase collections stay superuser-only. Replace the baseline migration during development instead of adding incremental migrations.
- Public pages read only the cached `publicsite.Snapshot`, fail closed when stale and never expose tokens, private content, user IDs or device IDs. Run `make ui-css` after template or class changes.
- The assistant is an untrusted proposal source: it may only choose from the filtered command view and can never bypass target resolution, permissions, policies or confirmations.
- Never log or expose `as_token` or `hs_token`; preserve registration tokens on regeneration. Never change `MATRIX_CRYPTO_PICKLE_KEY` after first start, and never reuse an E2EE device ID with new keys; E2EE identity resets go through the `bot_crypto_status` row.

To add a feature, create `internal/features/<name>/` with a `framework.Feature` (`Manifest` and `Register`), declare commands with `host.Command(framework.CommandSpec{...})`, register it in `internal/app/app.go`, and test denied roles, channel policies, persistence failures and chat boundaries. See [AGENTS.md](AGENTS.md) and [docs/architecture.md](docs/architecture.md).

### Release

`VERSION` uses `YYYY.MM.N`. Run `make version-bump`, then `make release-check release-test prune-releases build`. Pushing a changed `VERSION` to `main` (or manually dispatching the release workflow) creates the matching tag, GHCR image and GitHub release from the same commit. Pin exact versions for deployments; database downgrades require restoring a backup.
