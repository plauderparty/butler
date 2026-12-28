# Butler

Butler is a single-homeserver Matrix application-service bot with a modular
feature framework and an optional read-only public directory.

## What it does

The framework provides:

- a Matrix appservice connection with E2EE, durable outbox delivery and
  idempotent event processing;
- a fixed contextual permission model: `owner`, `admin`, `moderator`,
  `member`; features hardcode the minimum role they require;
- the `!butler <feature> <command>` command framework, including target
  resolution and Space subtree expansion;
- modular profile, avatar and direct-chat services.

Built-in features:

| Feature | Default | Required role | Purpose |
|---|---|---|---|
| Invite/kick guard | always on | Owner | Only the target Owner may invite Butler. Owner kicks are honoured; non-owner kicks are rejoined unless banned. |
| `bot-follow` | off | Owner | Keep Butler joined to channels and sub-Spaces of an enabled Space; leave removed/deleted managed rooms. |
| `member-follow` | off | Owner | Add current and future members of a Space and its sub-Spaces to verified channels/sub-Spaces. Forced joins on Tuwunel, invite fallback elsewhere. |
| `directory` | off | Owner | Publish a Space and its public channels with member and best-effort call activity. Private channels require explicit listing. |

Per the development policy there are no incremental migrations. The baseline
schema is replaced in place; use a fresh database when upgrading from an older
development build.

## Permissions

Roles are fixed and hierarchical: `owner > admin > moderator > member`.
Owner is creator or power level 100, admin 50, moderator 25. A channel with a
declared parent Space is governed by verified parent Space owners; its own
power levels cannot grant owner authority. Space owners can manage their whole
verified subtree.

No allowlist, manual approval or global operator can waive target ownership. Invitations with unknown authority use a quarantined temporary join
to verify live ownership and are rejected immediately if not owned.

## Commands

Every feature registers commands under the framework-owned `!butler` prefix:

```text
!butler help
!butler bot-follow enable|disable|status [--space <id|alias>]
!butler member-follow enable|disable|status [--space <id|alias>]
!butler member-follow [user] [--space <id|alias>]
!butler directory enable|disable|status [--space <id|alias>]
!butler directory list|unlist [--room <id|alias>]
```

- In a Space chat the default target is that Space and its whole subtree.
- In a channel chat the default target is just that channel.
- Use `--space` / `--room` to override.
- In a direct chat Butler always asks for the target (number, ID or alias)
  unless it is passed explicitly.

Enabling `member-follow` reports the effective mode: forced join on Tuwunel
with its admin join capability, otherwise invite-only where users must accept.
Membership is evaluated across the enabled Space and all verified sub-Spaces,
so a user who only joined a sub-Space is included. `!butler member-follow`
without a user queues all eligible members for the target Space tree.
`!butler member-follow <user>` joins that specified user into every verified
channel/sub-Space under the target Space without requiring Space membership.
A bare localpart such as `kalle` resolves to `@kalle:<bot server>`, while an
explicit other server is preserved so remote members can be invited. Forced
joins are used for local users on Tuwunel; invitations are the fallback and
are also used for remote users. Bans and explicit leaves are still skipped.
Private channels on non-Tuwunel homeservers also require an owner invite for
`bot-follow`.

## Public directory

Disabled by default. Both the server-wide switch (`PUBLIC_DIRECTORY_ENABLED`)
and a Space owner's `!butler directory enable` are required. Verified public
channels are listed automatically; private/invite-only channels need
`!butler directory list`. Activity includes member count and a best-effort
active `m.call.member` count (not a guarantee of audible participants). The
site is read-only and fail-closed.

## Development and deployment

Use the Docker-backed Make targets: `make test`, `make test-race`, `make vet`,
`make fmt-check`, `make registration`, `make up`. See [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md),
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) and [docs/OPERATIONS.md](docs/OPERATIONS.md).
