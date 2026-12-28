# Butler — AI and contributor guide

Butler is a single-homeserver Matrix client with a PocketBase backend and an
optional read-only public directory.

## Read first

- `docs/ARCHITECTURE.md` — layers, event flow and feature model.
- `docs/DEVELOPMENT.md` — checks and how to add a feature.
- `docs/OPERATIONS.md` — deployment and troubleshooting.

## Invariants

- Never change `MATRIX_DEVICE_ID` or the crypto pickle key after first start.
- Never send plaintext to an encrypted room; use the outbox.
- Never advance the Matrix sync token before a batch is processed.
- Never edit an applied migration; while in development replace the baseline
  instead of adding upgrade migrations.
- Never let a public page render unverified/private channel content, tokens or
  device identifiers.
- Only the contextual target Owner may invite Butler. Channel power levels do
  not override a declared parent Space hierarchy.
- Features hardcode their required role and use the framework command host;
  do not add ad-hoc permission or reply code inside a feature.
- Keep the build CGO-free (`CGO_ENABLED=0 -tags goolm`).

## Checks

```bash
gofmt -w $(find . -name '*.go' -not -path './.cache/*')
go vet -tags goolm ./...
go test -tags goolm ./...
go test -race -tags goolm ./...
```

## Repository map

`internal/appservice` appservice contract; `internal/matrix` transport/state/
outbox/E2EE; `internal/access` roles; `internal/spaces` verified hierarchy;
`internal/feature` feature contract; `internal/commands` `!butler` router;
`internal/guard` invite/kick authority; `internal/features/*` product features;
`internal/services/*` profile/avatar/forced-join modules; `internal/publicsite`
and `internal/ui` optional website; `internal/pb` schema constants;
`migrations` baseline schema.
