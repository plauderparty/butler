# plugins/

Compiled-in trusted plugins. Each plugin has its own folder and implements
`plugin.Plugin`.

## New plugin checklist

1. Create `plugins/<name>/plugin.go`.
2. Return a stable key/name/version from `Manifest`.
3. Register tools with `host.RegisterTool` and pages with `host.RegisterPage`.
4. Subscribe to events with `host.Subscribe`; set kinds/rooms/spaces/users.
5. Declare `InviteKinds`/`InvitePublicOnly` only if the plugin should claim
   invites.
6. Public pages must use only `ui.PageContext.Directory` and public status.
   Never expose private data.
7. Add the constructor to `internal/plugins/all.go`.
8. Add tests and update `docs/PLUGINS.md` if the contract changes.

Plugin schema changes belong in `migrations/` (or a plugin init migration);
never create collections ad hoc at request time. Rebuild the CSS if a plugin
page adds new utility classes.
