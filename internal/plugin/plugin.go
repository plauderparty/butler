// SPDX-License-Identifier: GPL-3.0-or-later

// Package plugin defines the compiled-in plugin contract. Plugins are trusted
// code, can register commands, event subscriptions and public pages, but must
// still go through the permission and scope checks in the host.
package plugin

import (
	"context"
	"encoding/json"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/directory"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/perms"
	"github.com/plauderparty/butler/internal/tools"
	"github.com/plauderparty/butler/internal/ui"
)

// Manifest describes a plugin in the admin UI.
type Manifest struct {
	Key            string
	Name           string
	Version        string
	Description    string
	DefaultEnabled bool
	// InviteKinds lists room kinds for which this plugin wants to receive
	// invites: room, space, call. Empty means the plugin never claims invites.
	InviteKinds []string
	// InvitePublicOnly restricts claims to publicly joinable rooms/spaces.
	InvitePublicOnly bool
}

// Plugin is the minimal contract. Register is called once at startup, even
// when the plugin is disabled, so its pages and tools can become available
// without a process restart. Start is only called for enabled plugins.
type Plugin interface {
	Manifest() Manifest
	Register(ctx context.Context, host *Host) error
}

// Starter is implemented by plugins with background work.
type Starter interface {
	Start(ctx context.Context) error
}

// Stopper is implemented by plugins with resources to release.
type Stopper interface {
	Stop(ctx context.Context) error
}

// Host is the per-plugin API. It is deliberately small; plugins that need more
// access are trusted code and must still respect the permission model.
type Host struct {
	Key       string
	Bot       *matrix.Bot
	App       core.App
	Config    *config.Config
	Tools     *tools.Registry
	Events    *events.Bus
	Resolver  *perms.Resolver
	Directory *directory.Service
	Pages     *ui.Registry
	Log       zerolog.Logger
	RawConfig json.RawMessage
}

// ConfigJSON returns the plugin's dashboard configuration as raw JSON.
func (h *Host) ConfigJSON() json.RawMessage {
	return append(json.RawMessage(nil), h.RawConfig...)
}

// Subscribe registers an event handler owned by this plugin. The host fills
// in the plugin key and applies enable/scope checks before dispatch.
func (h *Host) Subscribe(sub events.Subscription) func() {
	sub.Plugin = h.Key
	sub.System = false
	return h.Events.Subscribe(sub)
}

// RegisterPage registers a public page owned by this plugin.
func (h *Host) RegisterPage(page ui.Page) {
	if page.Plugin != h.Key {
		panic("plugin page has wrong plugin key: " + page.Plugin)
	}
	h.Pages.Register(page)
}

// RegisterTool registers a command tool. The tool metadata must carry the
// plugin key so the host can gate it when the plugin is disabled.
func (h *Host) RegisterTool(tool tools.Tool) {
	meta := tool.Meta()
	if meta.Plugin != h.Key {
		panic("plugin tool has wrong plugin key: " + meta.Key)
	}
	h.Tools.Register(tool)
}
