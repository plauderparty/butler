# Butler — contributor guide

Matrix bot on PocketBase. Behavior is defined by code and tests; docs are an overview only. See [README.md](README.md), [docs/reference.md](docs/reference.md) and [docs/architecture.md](docs/architecture.md). Before adding or changing a command, coding agents must follow [docs/command-contract.md](docs/command-contract.md).

## Invariants

- PocketBase stores intent and unfinished obligations, never observations copied from Matrix. Read [docs/data-policy.md](docs/data-policy.md) before adding durable state. Room, member, hierarchy and presence data are disposable in-memory projections; settings and protocol/work obligations are durable and must be deleted when settled. The public room snapshot may be cached in memory for at most 60 seconds and must fail closed when expired.
- Never reuse an E2EE device ID with new keys or change `MATRIX_CRYPTO_PICKLE_KEY` after first start. Butler generates random device IDs, persists them in `bot_crypto_status`, rotates them only through its E2EE reset path (delete the `cryptostatus001` row and restart), and preserves encrypted cross-signing seeds in `crypto_secrets` across device rotation.
- Never send plaintext to encrypted rooms or call `/send` outside the outbox; never advance the sync token before a batch is processed.
- Permissions come from Matrix room power levels for the target scope, resolved by the framework. No configurable grants or allowlists. Channel policies only narrow permissions. Unverified/private parent links fail closed.
- Rooms containing the local `@conduit` account (or configured `MATRIX_PROTECTED_USERS`) are sealed at the framework boundary: never listed, never a target, never exposed to features or the assistant, and never actionable. This is not configurable by Space owners.
- Features receive only the `framework.Host`; they never import transport (`matrix`), PocketBase (`pb`/`core`) or services directly. Matrix writes, joins/invites, outbox replies, settings, jobs and documents go through framework APIs.
- All PocketBase collections are superuser-only. Schema lives in the baseline migration and is replaced, not incrementally migrated, during development. Use typed fields, indexes, transactions, hooks and `WithContext`; keep durable state in PocketBase and only ephemeral data (rate limits, pending/chat state, queues) in memory.
- Public pages consume only the cached `publicsite.Snapshot`; fail closed when unavailable/stale. Never expose tokens, private content, user IDs or device IDs. Update CSS with `make ui-css` after template/class changes.
- Keep CGO-free (`CGO_ENABLED=0 -tags goolm`), appservice-only, no password/refresh/puppets/third-party native code. Never log/expose `as_token`/`hs_token`; preserve tokens on registration regeneration.
- The assistant is untrusted: it receives a filtered `command.ChatView` only, never invokes handlers, never builds syntax and never bypasses target resolution, Matrix permissions, channel policies or confirmations. Commands may explicitly declare an additive state change that executes directly after authorization and preflight (currently only temporary voice-room creation); all other model-driven state changes require sender-bound confirmation. Confirmation/target state is actor-bound. Rate limits and bounded fair queues protect ingress and inference.
- Boundary files: `internal/matrix` transport/E2EE; `internal/framework` contracts, permissions, command/chat boundary, storage/jobs/work; `internal/assistant` model client; `internal/features` domain logic; `internal/publicsite`/`ui` public output.

## Checks

```bash
gofmt -w $(find . -name '*.go' -not -path './.cache/*')
go vet -tags goolm ./...
go test -tags goolm ./...
go test -race -tags goolm ./...
```

Docker equivalents: `make fmt-check vet test test-race lint vuln build`.

## Adding a feature

1. Add `internal/features/<name>/` implementing `framework.Feature`: `Manifest()` with stable key, role, `ChatPolicy` and optional `ChannelAccess`, then `Register(host)`.
2. Register commands with `host.Command(framework.CommandSpec{...})`; declare parameters, target kinds, effect, optional per-command `Access`, and hide internal commands from chat.
3. Use `host.Rooms/Spaces/Actions/Members`, `host.Settings`, `host.Documents` and `host.Jobs`; subscribe to normalised events; use `host.OnStart`/`RunWatcher` for bounded work. Never query PocketBase or Matrix directly.
4. Add the feature to `internal/app/app.go`. Test denied roles/scopes, channel policies, persistence failures and chat boundaries.
