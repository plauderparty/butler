# Butler command contract

Audience: coding agents adding or changing compiled features. This file is not runtime assistant input and is not operator documentation. Code, tests and [data-policy.md](data-policy.md) remain authoritative.

## Register

- Register one executable leaf through `Host.Command`; use `Group` + `Name` for a path such as `space room add`.
- MUST make every canonical path globally unique. A leaf cannot also be a group.
- MUST use `Host.CommandGroup` only for display summary/order. Groups own nothing and inherit no access, surface, chat or policy.
- MAY share a group prefix with another feature. MUST keep the owning feature's manifest, access, policy, model metadata and handler.
- MUST give sibling commands explicit useful `Order` when the semantic sequence is not alphabetical.
- MUST declare `Manifest.RequiresEnable` for room-facing features that must default off per target, plus an owner-only direct-chat enable/disable or setup flow. Missing settings mean disabled; direct-chat configuration and explicit owner commands remain available.
- MUST NOT encode an action choice as a parameter enum when actions differ in effect, permission, confirmation, applicability or parameters. Register separate leaves.

## Surface

- Administrative, configuration, setup, cleanup, policy and diagnostic commands MUST be `DirectOnly`.
- Group chats expose member capabilities only. Direct chat is the administration surface.
- A member action MUST act on its source context with `ContextOnly` (and `ContextAvailable` when narrow applicability is known). It MUST NOT prompt for another room or Space.
- Direct-chat targets use the sole eligible target automatically. With several choices, show the framework chooser. `--space`/`--room` are explicit overrides only.
- MUST NOT add an administration command to a group just because the actor is an owner there.

## Authority

- Matrix room power levels for the actual target scope decide authority. Declarations only narrow; they never grant.
- MUST refresh current state, membership and effective event power at every mutation decision. Warm projections may discover candidates only.
- Operations touching two Matrix scopes MUST check authority and Butler capability in every scope they mutate. Unlinking may require parent authority only, but reciprocal cleanup is best effort and MUST be reported when incomplete.
- MUST use the framework boundary for Matrix/state/action access. Features MUST NOT import `internal/matrix`, PocketBase or transport clients.
- MUST seal protected rooms (`@conduit` and configured protected users): never list, reveal, target, describe or mutate them.
- MUST fail closed when protection, membership, hierarchy, freshness or permission cannot be established.
- MUST verify object kind, self-links and hierarchy cycles before linking a Space child.

## State

- Matrix is authoritative for rooms, Spaces, members, power, hierarchy, aliases, presence and calls. PocketBase stores intent/obligations only; read [data-policy.md](data-policy.md).
- MUST NOT persist or durably cache Matrix observations. Must not create shadow hierarchy tables.
- MUST make external writes idempotent, report partial success accurately and be safe to retry.
- MUST make destructive and unlink operations select exactly one concrete object per command and confirmation. MUST reject wildcards, `all`, delimiters and bulk selectors; never offer an "everything in this Space" shortcut.
- MUST NOT mutate state from `Applicable`, preflight, discovery or model metadata.
- MUST NOT claim an action succeeded when it was a no-op or only partly completed.

## Assistant exposure

- MUST set real `Effect`; destructive commands MUST have `Preflight` and confirmation.
- MUST use `Applicable` for current read-only usefulness. It filters choices/discovery; execution still revalidates.
- MUST offer state-changing alternatives only when useful: no enable action when enabled, no remove action with nothing to remove. Do not add redundant status/diagnostic commands; if needed, make them typed-only with `HiddenFromChat`.
- A primary read operation users request may stay model-visible.
- MUST provide a unique stable `Model.Name` and a terse handcrafted `Model.Description` that states what the action does and when not to use it for every chat-visible command. Do not derive model instructions from CLI summaries; there is no separate examples field because it would duplicate the description in every model request.
- MUST describe model-facing parameter meanings with a terse `Parameter.ModelSummary` when the human `Summary` would be ambiguous. Parameter names, types, requiredness and enum values are exposed in the tool schema; prose from `Summary` is only a fallback when `ModelSummary` is absent.
- MUST make chat discovery state-accurate with `Applicable`/`ContextAvailable`: do not offer an action that can only fail for the actor's current state (for example room management without an active room or creation when one already exists).
- MAY register one read-only `Host.ChatContext` provider per feature to explain live availability or ownership facts to the assistant. It MUST only read live, already-authorized state, MUST NOT mutate Matrix/storage/discovery, MUST be bounded and MUST never expose protected rooms, other users' private resources, IDs or policy internals.
- MUST expose trusted, bounded choices through `ModelParameters` or framework target choices when the model must select an object. The model MUST NOT invent free-form room/Space targets or identifiers.
- MUST keep administrator commands out of group model catalogs through `DirectOnly`.
- MUST NOT add confirmation bypasses. `SkipConfirmation` is only for the explicitly additive temporary voice-room creation exception. For an action blocked only by a missing choice or detail, state that rule in the model description and use the assistant's `ask_user` pending-action mechanism rather than silently choosing a default or substituting a status action.
- Confirmations MUST describe the concrete effect and target name. They MUST be shown only after successful preflight and all checks MUST rerun on confirmation. Keep `Confirm` to a short action phrase; `{target}` and validated parameter names such as `{users}` are expanded into a one-line yes/no question, and arguments not named in the template are appended for review.

## Handlers and output

- MUST validate all arguments and recheck authorization, freshness and preconditions inside the handler; never trust model selection, target prompts or prior preflight.
- MUST use framework target/label/policy APIs and return plain bounded text.
- MUST distinguish: no-op/already true, success, partial success and failure.
- MUST use `remove`/unlink language when the underlying room survives. Do not call it delete.
- MUST NOT leak protected-room names, IDs, existence or policy internals in errors.
- MUST avoid one-command feature bloat: prefer one coherent noun/action family with state-specific applicability over many near-duplicate commands.

## Recipes

Direct-chat administration mutation:

```go
Group: []string{"space", "room"}, Order: 30, Name: "remove",
DirectOnly: true, Targets: []framework.Kind{framework.KindSpace},
Effect: framework.EffectDestructive, Applicable: applyCheck, Preflight: preflightCheck,
Confirm: "remove this room from {target} without deleting it",
Model: &framework.ModelHint{Name: "space_room_remove", Description: "..."},
Parameters: []framework.Parameter{...}, Handler: handlerThatRevalidates,
```

Channel member action:

```go
Group: []string{"voice", "room"}, Name: "create",
ContextOnly: true, ContextAvailable: availableHere, Effect: framework.EffectChange,
Access: &framework.AccessRule{Role: framework.Member}, Preflight: preflight,
Model: &framework.ModelHint{Name: "voice_create", Description: "..."}, Handler: handler,
```

Typed-only diagnostic/maintenance command:

```go
Group: []string{"space", "bot"}, Name: "status",
DirectOnly: true, HiddenFromChat: true, Targets: []framework.Kind{framework.KindSpace},
Effect: framework.EffectReadOnly, Handler: handler,
```
