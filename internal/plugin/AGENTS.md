# internal/plugin

The compiled-in plugin contract and registry.

- `Plugin.Manifest` identifies the plugin and declares invite claims.
- `Plugin.Register` may register tools and public pages and subscribe to events.
- `Host` is the only supported API. `host.RegisterTool` requires
  `Meta.Plugin == Host.Key`.
- Disabled plugins still register, but tools, subscriptions and pages are
  gated at request time. Background starters run only for enabled plugins.
- Plugin scopes live in `plugin_scopes`; no rows means global.
- Plugins are trusted code. Public pages remain read-only and must use the
  public directory API only.

To add a plugin: create `plugins/<name>`, implement `Manifest` and `Register`,
then append the constructor to `internal/plugins/all.go`.
