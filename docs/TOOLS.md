# Tools

## Interface

```go
type Tool interface {
	Key() string
	Meta() Meta
	Commands() []Command
	Execute(ctx context.Context, inv *Invocation) (*Result, error)
}
```

`Invocation` carries the resolved context:

```go
type Invocation struct {
	Bot      *matrix.Bot
	Registry *Registry
	Actor    id.UserID
	RoomID   id.RoomID
	Event    *event.Event
	Env      *matrix.Context // kind, DM/call/thread, spaces, power levels
	Command  string
	Args     []string
	Raw      string
	Spec     perms.ToolSpec
	Decision perms.Decision
}
```

`Result` can return plain text, an HTML body, mentions, a notice flag or
`NoReply`. The registry sends the result and writes an audit row.

## Built-in commands

| Command | Purpose |
|---|---|
| `!help [tool]` | List allowed tools or tool details |
| `!ping` | Liveness |
| `!status` | Uptime, sync age, device fingerprint, queues, auth error |
| `!whoami` | Actor, roles, room kind, power levels, spaces |
| `!echo <text>` | Reference tool |
| `!note add\|list\|del` | Room notes in `tool_notes` |
| `!remind <10m\|2h\|1d\|RFC3339> <text>`, `!remind list`, `!remind cancel <id>` | One-shot job |
| `!warn <user> <reason>`, `!warn list [user]`, `!warn clear <user>` | Warnings in `tool_warnings` |
| `!mod kick\|ban\|unban <user> [reason]`, `!mod redact <event> [reason]` | Moderation with power-level checks |
| `!invite list\|accept\|deny\|info <room>` | Manual invite approvals |
| `!join <room-or-alias>` | Rate-limited join |
| `!leave [room]` | Leave a room; a space also leaves children when configured |
| `!space list\|sync\|children\|leave <space>`, `!space autojoin on\|off\|status\|scan <space>` | Space management and enrollment |
| `!schedule add <min> <hour> <dom> <mon> <dow>\|@macro <text>`, `!schedule list\|pause\|resume\|del` | Cron announcements |
| `!audit [n]` | Recent audit entries |
| `!profile show\|apply` | Show or push profile and presence |
| `!config show` / `!config set <key> <value>` | Runtime policy settings |
| `!reload` | Reload settings and tool metadata |
| `!directory status\|hide\|show\|show-members\|refresh` | Public website visibility |

Default grants:

- `everyone`: help, ping, status, whoami, echo
- `moderator`: mod, note, warn, remind, echo
- `admin`: invite, join, leave, space, schedule, profile, remind, note, warn, mod, echo, directory
- `owner`: audit, config, reload, profile, space, invite, schedule, directory

Edit them in the dashboard.

## Target-changing tools

Tools that act on a room/space other than the invocation room must call the
helpers in `internal/tools/authority.go`:

- `targetRoomAdmin` — actor must be admin in the target
- `targetSpaceAdmin` — same, and the target must be a space
- `requireJoinedTarget` — target must also be joined

The invocation room's power level is never enough to approve an invite or
leave an unrelated room.

## Per-room and per-space overrides

`tool_scopes` rows are merged by `Registry.ToolSpecFor` after the base `tools`
row. More specific scopes win (`user` > `room` > `space` > `global`). The
JSON `config` object supports:

```json
{
  "enabled": true,
  "cooldown_seconds": 5,
  "rate_limit": {"per_user_per_minute": 3, "per_room_per_minute": 10},
  "default_policy": "deny",
  "min_power_level": 50
}
```

Use `FieldScopeEnabled` on the row to turn the override on. The global command
ceiling is configured in `bot_settings` / `BOT_COMMAND_*` and still applies.

## Plugin tools

A plugin registers a tool through `host.RegisterTool`. Its metadata must set
`Plugin` to the owning plugin key and `Builtin=false`; registration panics
otherwise. Disabled plugins are gated before execution and hidden from
`!help`.

## Adding a tool

1. Create `internal/tools/builtin_mytool.go`:

```go
type myTool struct{ baseTool }

func newMyTool() *myTool {
	meta := newMeta("mytool", "My tool", "Does something useful.", "misc",
		Command{Name: "mytool", Usage: "!mytool <arg>", Description: "Explain the command"})
	meta.MinPowerLevel = 0
	meta.CooldownSeconds = 2
	return &myTool{baseTool{meta: meta}}
}

func (t *myTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) == 0 {
		return nil, UsageError("usage: !mytool <arg>")
	}
	// Read or write PocketBase through inv.Bot.App().
	return &Result{Text: "ok: " + inv.Args[0]}, nil
}
```

2. Register it in `Builtins()` in `builtin_core.go`.
3. Start the bot. `SyncBuiltins` creates the `tools` row if missing and
   refreshes descriptive metadata; `enabled`, policies, limits and scopes are
   preserved.
4. Grant it to a group in the dashboard.

Rules of thumb:

- Never call `/send` directly; return a `Result` or enqueue through
  `inv.Bot.SendText` when you need background delivery.
- Never trust text from a Matrix event as HTML. Use `matrix.EscapeHTML`.
- Keep execution under the 45-second registry timeout; long work belongs in a
  job.
- Audit is automatic for every invocation; add detail only when it helps.

## Jobs

Tools create rows in `bot_jobs` with `createJob` (see `builtin_data.go`).
Payloads carry `text` and an optional `mention`. The job runner re-checks the
creator's permission before each run and sends through the outbox.

Kinds:

- `once`: `next_run_at` is required; the job is marked `done` after delivery.
- `interval`: `schedule` is a Go duration (`1h`, `24h`).
- `cron`: `schedule` is a five-field numeric cron expression (minute, hour,
  day of month, month, day of week). Names such as `mon` are not supported by
  PocketBase's parser; use numbers (`1-5`) or macros like `@daily`.

## Rate limits

`tools.cooldown_seconds` enforces a per-user cooldown.
`tools.rate_limit` accepts:

```json
{"per_user_per_minute": 5, "per_room_per_minute": 20}
```

Limits are in memory and reset on restart, which is fine for abuse control.
