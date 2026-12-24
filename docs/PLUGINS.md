# Plugins

Plugins are **compiled-in Go modules**. They are trusted code and are built into
the same binary as Butler; there is no runtime `.so` loading. This keeps the
deployment reproducible and avoids Go plugin-version traps. Untrusted plugins
would need an out-of-process or WASM host and are not supported.

## Contract

```go
type Plugin interface {
    Manifest() Manifest
    Register(ctx context.Context, host *Host) error
}

type Manifest struct {
    Key, Name, Version, Description string
    DefaultEnabled bool
    InviteKinds []string      // room, space, call
    InvitePublicOnly bool
}
```

Optional lifecycle interfaces:

```go
type Starter interface { Start(context.Context) error }
type Stopper interface { Stop(context.Context) error }
```

The registry calls `Register` for every compiled-in plugin, even when it is
disabled, so tools/pages/subscriptions can become active after an admin
enable. `Start` runs only for plugins enabled at process start; restart after
changing background-work enablement.

## Host API

`plugin.Host` provides:

- `Bot`, `App`, `Config`
- `Tools` (ordinary tool registry)
- `Events` (internal bus)
- `Resolver`, `Directory`, `Pages`
- `Log`
- `ConfigJSON()` and `RawConfig`

Helpers:

- `host.RegisterTool(tool)` enforces `Meta.Plugin == Host.Key`.
- `host.Subscribe(subscription)` fills in the plugin key; enable/scope gates
  are applied before delivery.
- `host.RegisterPage(ui.Page)` adds a public sub-page.

The host is deliberately small. A plugin that needs raw database access is
trusted code; it must still not expose private data on a public page.

## Enable and scope

`plugins` rows control the global enable switch. `plugin_scopes` rows restrict
event delivery and public page visibility:

| scope_type | scope_id |
|---|---|
| `global` | empty |
| `space` | space room ID |
| `room` | room ID |
| `user` | MXID |
| `dm` | empty |

No scope rows means global. A disabled plugin receives no events, its tools
are gated, and its public pages return 404.

## Events

Subscribe with normalised events from `internal/events`:

```go
host.Subscribe(events.Subscription{
    Kinds: []events.Kind{events.KindMessage, events.KindMember},
    Spaces: []id.RoomID{"!space:example.org"},
    Handler: func(ctx context.Context, evt events.Event) error {
        // ...
        return nil
    },
})
```

Supported kinds: `message`, `room.state`, `room.member`, `room.invite`,
`space.child`, `room.upgrade`, `command`, `job`, `plugin.config`,
`directory.sync`.

The bus is bounded, asynchronous and in-memory. A full queue or process crash
can lose queued deliveries; a retried Matrix batch can publish an event again.
Handlers must therefore be idempotent, should reconcile from current state when
they start, and must not block. Long work belongs in a job. Matrix state is
updated before an event is published, and commands are published after
permission checks.

## Invite claims

In the non-`admin` invite modes, an invite is auto-joinable only when a plugin
or the core public directory claims it. (`admin` mode accepts verified room
admins directly and does not require a claim.) `ClaimInvite` checks enabled
plugins in order:

- `InviteKinds` contains the room kind.
- `InvitePublicOnly` is satisfied.

The core directory claims public `room`, `space` and `call` invites. Private
rooms require an explicit plugin. Plugin scopes are applied before joining, so
a plugin scoped to one space cannot claim an unknown child room. Unclaimed
invites become manual approvals. This is in addition to the inviter-admin
check.

## Public pages

```go
host.RegisterPage(ui.Page{
    Plugin: "my-plugin",
    Title:  "My page",
    Nav:    true,
    Order:  10,
    Render: func(ctx context.Context, pctx *ui.PageContext) (template.HTML, error) {
        snap := pctx.Directory.Current()
        // only listed/public data
        return template.HTML(fragment), nil
    },
})
```

Pages are public and read-only. They may show only public directory data and
public Butler status. Never render private rooms, member names (unless
explicitly opt-in), tokens, device IDs or admin config. Add public route
handling through the page registry, not a new HTTP listener.

## Configuration and migrations

Plugin config is a JSON object in `plugins.config`; read it with
`ConfigJSON` at registration. Config is a startup snapshot; restart to apply a
dashboard change. Validate it in `Register` if needed. Schema changes belong in a
new migration under `migrations/` (or a plugin-local `init` using PocketBase's
migration registry if the table is plugin-owned). Never create collections at
request time.

## Checklist

1. Create `plugins/<name>/plugin.go`.
2. Implement `Manifest` and `Register`.
3. Declare event subscriptions, tools, invite claims and public pages.
4. Add the constructor to `internal/plugins/all.go`.
5. Add tests for gating, invite claims and public-page data boundaries.
6. Add `plugins/<name>/AGENTS.md` if the plugin has non-obvious rules.
7. Rebuild the public CSS with `make ui-css` if you add utility classes.
8. Run `go test -tags goolm ./...`, `go vet -tags goolm ./...` and race tests.
