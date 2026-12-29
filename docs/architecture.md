# Architecture overview

Code is the source of truth; this file records only the main boundaries.

## Framework boundary

`internal/framework` owns everything features should not reimplement:

- **Contracts/registry** (`framework.go`, `registry.go`, `host.go`): manifests, commands, access rules, chat policy, settings, documents, durable jobs and lifecycle workers.
- **Matrix facade** (`services.go`): read-only room/Space queries and intent-level actions (create call rooms with initial state/power levels, join queue, invite, leave, kick, join-rule updates, reciprocal Space links, state reads, forced joins). Features never receive `*matrix.Bot`.
- **Permissions** (`access/`, `spaces/`): roles and event capabilities derived from Matrix `m.room.power_levels` for the target scope. Channel authority follows verified parent Spaces for Space-governed commands; commands that declare room-local authority (such as directory room targets) use the target room's own power levels. The framework checks actor authority and Butler capability separately.
- **Command API** (`command/`): parsing, argument validation, source-bound target scope, Matrix + channel-policy checks, bounded handler contexts, confirmation/target state, filtered tool views, per-feature originator/shared conversation keys, per-actor command cooldown and pending bounds. Typed commands, assistant tools and confirmations all reach the same execution boundary, which revalidates everything before invoking the feature callback.
- **Persistence** (`store/`): PocketBase collections with unique indexes and transactions for feature settings, channel policies, feature documents and durable jobs. Collection changes invalidate caches through collection-scoped hooks in `internal/app`.
- **Runtime primitives** (`work/`): reconciling watchers, bounded token-bucket rate limits, single-flight cooldown gates and per-key fair queues.

`internal/assistant` only talks to the local model: it projects the filtered command view into model tools, parses at most one tool call or plain-text reply, and hands the call back to the command API. It has no database, Matrix credentials or permission logic.

## Feature contracts

Features provide metadata, command handlers, domain logic and declarations only:

- **Access**: manifest default role or per-command override, evaluated by the framework per target scope.
- **Chat policy**: disabled, `originator` (history scoped to the requesting user) or `shared` (explicit multi-user opt-in). Triggers are feature-owned and matched only when the feature is available for that actor/room.
- **Channel access/policies**: default inherited or allowlist-only; owners narrow allowed commands and chat via `channel-policy`. Policies are stored in PocketBase and never widen Matrix authority.
- **Actions and state**: features request Matrix intent through `Host.Actions/Members`, and store settings/state/jobs through `Host` wrappers.

## AI and DoS flow

1. Ingress rate limits reject floods before parsing or database work.
2. Chat admission requires a mention or an eligible feature trigger; sender admission is checked.
3. `Router.ChatView` filters features and commands by Matrix role, channel policy, concrete authorized target and chat mode. Only this view becomes model tools. A direct chat offers commands for the owner's authorized Spaces/rooms; a group conversation is confined to the current room and its verified enclosing Space, never another owned Space.
4. A per-actor AI request gate allows one outstanding request and a short cooldown before inference. The fair queue bounds total and per-conversation pending jobs; stale jobs expire. One worker matches the single inference slot.
5. The model returns at most one tool call or plain text. Tools have no target argument: Butler chooses targets through server-rendered choices. The command API revalidates arguments, chat scope, channel policy, role and scope before execution; model output has no authority.
6. State changes wait for the same actor's confirmation in the same room. Confirmations rerun all checks and the command cooldown. Pending target/confirmation state is bounded and expires; follow-up replies never reach the model.
7. Every command invocation, whether typed, tool-driven or confirmed, passes one per-actor command gate (one in flight, one second between starts) before the feature callback. Handlers run with timeouts; long work uses durable framework jobs with backoff.

## Public directory

`internal/features/publicdirectory` builds snapshots from cached Matrix state only: top-level Space communities with listed nested Spaces/channels, plus standalone top-level rooms that are not structurally part of any Space. The public site serves only cached, fresh snapshots and fails closed on unavailable metadata.

`internal/ui` is server-rendered Go templates with no client JavaScript. It exposes `/`, `/communities` (paginated), `/communities/{slug}`, `/rooms` (paginated) and `/status` in every locale. Views, ranking, pagination and community tree presentation live in `views.go`/`pagination.go`; templates share card, avatar and pagination components. Activity ranking is member count only. Standalone room avatars are indexed with community entries so the same token/digest-open path serves them.
