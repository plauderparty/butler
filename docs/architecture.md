# Architecture overview

Code is the source of truth; this file records only the main boundaries.

## Framework boundary

`internal/framework` owns everything features should not reimplement:

- **Contracts/registry** (`framework.go`, `registry.go`, `host.go`): manifests, commands, access rules, chat policy, settings, documents, durable jobs and lifecycle workers.
- **Matrix facade** (`services.go`): read-only room/Space queries and intent-level actions (create call rooms with initial state/power levels, join queue, invite, leave, kick, join-rule updates, reciprocal Space links, state reads, forced joins). Features never receive `*matrix.Bot`.
- **Permissions** (`access/`, `spaces/`): roles and event capabilities derived from Matrix `m.room.power_levels` for the target scope. Channel authority follows verified parent Spaces for Space-governed commands; commands that declare room-local authority (such as directory room targets) use the target room's own power levels. The framework checks actor authority and Butler capability separately.
- **Command API** (`command/`): parsing, argument validation, source-bound target scope, Matrix + channel-policy checks, bounded handler contexts, confirmation/target/clarification state, filtered tool views, per-actor command cooldown and pending bounds. Typed commands, assistant tools and confirmations all reach the same execution boundary, which revalidates everything before invoking the feature callback.
- **Persistence** (`store/`): PocketBase collections with unique indexes and transactions for feature settings, channel policies, feature documents and durable jobs. Collection changes invalidate caches through collection-scoped hooks in `internal/app`.
- **Runtime primitives** (`work/`): reconciling watchers, bounded token-bucket rate limits, single-flight cooldown gates and per-key fair queues.

`internal/assistant` only talks to the local model: it projects the filtered command view into one compact action catalog and a matching constrained-response schema using handcrafted AI-only metadata, validates one action, reply or clarifying question, and hands an action back to the command API. It keeps no conversation history and has no database, Matrix credentials or permission logic.

## Feature contracts

Features provide metadata, command handlers, domain logic and declarations only:

- **Access**: manifest default role or per-command override, evaluated by the framework per target scope.
- **Chat policy**: a feature declares whether it participates in AI chat; per-command model metadata provides a short tool name and description separate from human CLI help. Triggers are feature-owned and matched only when the feature is available for that actor/room.
- **Channel access/policies**: default inherited or allowlist-only; owners narrow allowed commands and chat via `channel-policy`. Policies are stored in PocketBase and never widen Matrix authority.
- **Actions and state**: features request Matrix intent through `Host.Actions/Members`, and store settings/state/jobs through `Host` wrappers.

## AI and DoS flow

1. Ingress rate limits reject floods before parsing or database work.
2. Chat admission requires a mention or an eligible feature trigger; sender admission is checked.
3. `Router.ChatView` filters features and commands by Matrix role, channel policy and concrete authorized target. Only this view becomes the model's prompt action catalog and constrained response schema, projected from handcrafted AI-only command hints plus parameter names and enums. Commands may supply trusted, context-specific model parameter choices (for example only the configured destination Spaces); the model never supplies free-form room or Space targets. A direct chat offers commands for the owner's authorized Spaces/rooms; a group conversation is confined to the current room and its verified enclosing Space, never another owned Space.
4. One worker keeps inference serialized, and llama-server has a single slot so consecutive requests for the same permission-specific prompt prefix can reuse its KV cache. Every model-bound request, including an answer to an assistant question, gets a bounded fair queue ticket keyed by room and actor; framework target/confirmation replies use a separate immediate lane and never invoke the model or show an AI waiting message. A request is accepted with one silent, replaceable message showing its funny text and exact number of requests the scheduler will start first. It changes to plain thinking text when inference starts, never shows an estimated completion percentage, and is replaced by the first visible response or removed when no response is produced. Queue changes are coalesced and each message is edited at most once per second, only when its text changes. A question note is restored if its queued reply expires before inference. Error replies are sent only for admitted requests, so failures cannot amplify spam. Delivery, progress edits, final edits and redactions use the durable outbox, so they survive restarts and encrypted rooms never fall back to plaintext.
5. Requests are stateless: a terse fixed system prompt, the actor's compact executable action catalog and the current user message only. The model returns exactly one grammar-constrained branch: an action, an `ask` question or a `say` reply. A model action carries an intent and arguments, never a target: Butler derives the target from the authenticated source conversation and its own authorized choices, prompting only for a real ambiguity. A command may be context-only (member voice commands use the source request channel), or restrict choices to feature-owned resources; rooms containing a protected account such as local `@conduit` are removed at the framework boundary. A rejected structural action or failed command preflight gets at most one bounded correction turn without target or permission internals, and is never executed without revalidation. Destructive confirmations are shown only after read-only preflight validation and repeat all checks when confirmed. Additive state changes may explicitly opt out of assistant confirmation (temporary voice-room creation is the only such command); typed commands remain direct. A clarifying question stores one bounded actor+room-bound note (compact localpart usernames for lists) that is attached once to the next accepted reply; target/confirmation replies never reach the model. The command API revalidates arguments, chat scope, channel policy, role and scope before execution; model output has no authority.
6. State changes wait for the same actor's confirmation in the same room, except commands that explicitly declare an additive skip-confirmation path (currently only temporary voice-room creation). Confirmations rerun all checks, including context-specific parameter validation, and the command cooldown. Pending target, confirmation and clarification state is bounded and expires.
7. Every command invocation, whether typed, tool-driven or confirmed, passes one per-actor command gate (one in flight, one second between starts) before the feature callback. Handlers run with timeouts; long work uses durable framework jobs with backoff.

## Public directory

`internal/features/publicdirectory` builds snapshots from cached Matrix state only: top-level Space communities with listed nested Spaces/channels, plus standalone top-level rooms that are not structurally part of any Space. The public site serves only cached, fresh snapshots and fails closed on unavailable metadata.

`internal/ui` is server-rendered Go templates with no client JavaScript. It exposes `/`, `/communities` (paginated), `/communities/{slug}`, `/rooms` (paginated) and `/status` in every locale. Views, ranking, pagination and community tree presentation live in `views.go`/`pagination.go`; templates share card, avatar and pagination components. Activity ranking is member count only. Standalone room avatars are indexed with community entries so the same token/digest-open path serves them.
