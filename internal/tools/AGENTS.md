# internal/tools

Command registry and built-ins. A tool is a self-contained command with
metadata and an `Execute` method. Permission, rate limit and audit wrapping
happen in `Registry.HandleMatrixEvent`.

- Use `targetRoomAdmin`/`targetSpaceAdmin`/`requireJoinedTarget` before acting
  on a target room or space. Never trust the invocation room for target-level
  operations.
- `tool_scopes` overrides are merged by `ToolSpecFor`; use them for per-room
  rate limits and enable switches.
- Plugin tools must set `Meta.Plugin` and `Meta.Builtin=false`.
- Return `UsageError` for bad input; return `Result` for output.
- Never call `/send` directly; return a result or use `Bot.SendText` for
  background delivery.
- Audit is automatic. Do not log secrets or user content unnecessarily.
