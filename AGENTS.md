# Butler — AI and contributor guide

Butler is a single-homeserver Matrix client with a PocketBase backend, a
compiled-in plugin host, and a public read-only directory website.

## Read first

- `docs/ARCHITECTURE.md` — process, event flow, delivery guarantees.
- `docs/PERMISSIONS.md` — roles, grants, target authority.
- `docs/PLUGINS.md` — plugin contract and how to add one.
- `docs/DIRECTORY.md` — public directory visibility contract.
- `docs/DEVELOPMENT.md` — build, test and CSS workflow.

## Invariants

- Never change `MATRIX_DEVICE_ID` or the crypto pickle key after first start.
- Never send plaintext to an encrypted room; use the outbox.
- Never advance the Matrix sync token before a batch is processed.
- Never edit an applied migration; add a new file under `migrations/`.
- Never let a public page render private rooms, member lists, tokens or
  device identifiers. If visibility is unverified, hide the entry.
- Privileged actions must check authority in the *target* room/space, not only
  where the command was typed.
- Compiled-in plugins are trusted code, but they must still use the host and
  permission checks.
- Keep the build CGO-free (`CGO_ENABLED=0 -tags goolm`).

## Checks

```bash
gofmt -w $(find . -name '*.go' -not -path './.cache/*')
go vet -tags goolm ./...
go test -tags goolm ./...
go test -race -tags goolm ./...
```

The public CSS is generated from `internal/ui/src/styles.css`; see
`make ui-css` only when templates or utility classes change.

## Repository map

`internal/matrix` client and state, `internal/events` bus, `internal/plugin`
host contract, `internal/plugins` compile-time registry, `plugins/*` actual
plugins, `internal/directory` public directory, `internal/ui` website,
`internal/perms` grants, `internal/tools` commands, `migrations` schema.
