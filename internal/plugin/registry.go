// SPDX-License-Identifier: GPL-3.0-or-later

package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/directory"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/perms"
	"github.com/plauderparty/butler/internal/tools"
	"github.com/plauderparty/butler/internal/ui"
)

type scope struct {
	Type    string
	ID      string
	Enabled bool
}

// Registry owns compiled-in plugins and their database enable/scope state.
type Registry struct {
	bot      *matrix.Bot
	app      core.App
	cfg      *config.Config
	resolver *perms.Resolver
	tools    *tools.Registry
	bus      *events.Bus
	dir      *directory.Service
	pages    *ui.Registry
	log      zerolog.Logger

	parallelMu sync.RWMutex
	plugins    []Plugin
	byKey      map[string]Plugin
	records    map[string]*core.Record
	enabled    map[string]bool
	scopes     map[string][]scope
	scopesAt   time.Time
	started    map[string]bool
}

// New creates an empty registry.
func New(bot *matrix.Bot, app core.App, cfg *config.Config, resolver *perms.Resolver,
	toolRegistry *tools.Registry, bus *events.Bus, dir *directory.Service,
	pages *ui.Registry, log zerolog.Logger) *Registry {
	return &Registry{
		bot:      bot,
		app:      app,
		cfg:      cfg,
		resolver: resolver,
		tools:    toolRegistry,
		bus:      bus,
		dir:      dir,
		pages:    pages,
		log:      log.With().Str("component", "plugins").Logger(),
		byKey:    make(map[string]Plugin),
		records:  make(map[string]*core.Record),
		enabled:  make(map[string]bool),
		scopes:   make(map[string][]scope),
		started:  make(map[string]bool),
	}
}

// Add makes a plugin known. Call Sync before RegisterAll.
func (r *Registry) Add(p Plugin) {
	m := p.Manifest()
	if m.Key == "" {
		panic("plugin without key")
	}
	r.parallelMu.Lock()
	defer r.parallelMu.Unlock()
	if _, exists := r.byKey[m.Key]; exists {
		panic("plugin registered twice: " + m.Key)
	}
	r.byKey[m.Key] = p
	r.plugins = append(r.plugins, p)
}

// Sync ensures plugin rows exist and refreshes enable/scope state.
func (r *Registry) Sync() error {
	collection, err := r.app.FindCollectionByNameOrId(pb.CollectionPlugins)
	if err != nil {
		return err
	}
	records, err := r.app.FindAllRecords(collection)
	if err != nil {
		return err
	}
	existing := make(map[string]*core.Record, len(records))
	for _, rec := range records {
		existing[rec.GetString(pb.FieldPluginKey)] = rec
	}

	r.parallelMu.RLock()
	plugins := append([]Plugin(nil), r.plugins...)
	r.parallelMu.RUnlock()

	for _, p := range plugins {
		m := p.Manifest()
		rec := existing[m.Key]
		created := false
		if rec == nil {
			rec = core.NewRecord(collection)
			rec.Set(pb.FieldPluginKey, m.Key)
			rec.Set(pb.FieldEnabled, m.DefaultEnabled)
			rec.Set(pb.FieldPluginConfig, map[string]any{})
			created = true
		}
		rec.Set(pb.FieldName, m.Name)
		rec.Set(pb.FieldVersion, m.Version)
		rec.Set(pb.FieldDescription, m.Description)
		rec.Set(pb.FieldBuiltin, true)
		if err := r.app.Save(rec); err != nil {
			return fmt.Errorf("sync plugin %s: %w", m.Key, err)
		}
		existing[m.Key] = rec
		if created {
			r.log.Info().Str("plugin", m.Key).Msg("created plugin record")
		}
	}

	r.parallelMu.Lock()
	r.records = existing
	for key, rec := range existing {
		r.enabled[key] = rec.GetBool(pb.FieldEnabled)
	}
	r.parallelMu.Unlock()
	return r.reloadScopes()
}

// RegisterAll calls Register on every known plugin. Disabled plugins still
// register pages/tools/subscriptions; the host gates them at request time.
func (r *Registry) RegisterAll(ctx context.Context) error {
	r.parallelMu.RLock()
	plugins := append([]Plugin(nil), r.plugins...)
	r.parallelMu.RUnlock()

	for _, p := range plugins {
		m := p.Manifest()
		rec := r.record(m.Key)
		host := &Host{
			Key:       m.Key,
			Bot:       r.bot,
			App:       r.app,
			Config:    r.cfg,
			Tools:     r.tools,
			Events:    r.bus,
			Resolver:  r.resolver,
			Directory: r.dir,
			Pages:     r.pages,
			Log:       r.log.With().Str("plugin", m.Key).Logger(),
		}
		if rec != nil {
			if raw := rec.Get(pb.FieldPluginConfig); raw != nil {
				if data, err := json.Marshal(raw); err == nil {
					host.RawConfig = data
				}
			}
		}
		if err := p.Register(ctx, host); err != nil {
			return fmt.Errorf("register plugin %s: %w", m.Key, err)
		}
	}
	return nil
}

// StartAll starts enabled plugins.
func (r *Registry) StartAll(ctx context.Context) error {
	r.parallelMu.RLock()
	plugins := append([]Plugin(nil), r.plugins...)
	r.parallelMu.RUnlock()
	for _, p := range plugins {
		key := p.Manifest().Key
		if !r.Enabled(key) {
			continue
		}
		starter, ok := p.(Starter)
		if !ok {
			continue
		}
		if err := starter.Start(ctx); err != nil {
			return fmt.Errorf("start plugin %s: %w", key, err)
		}
		r.parallelMu.Lock()
		r.started[key] = true
		r.parallelMu.Unlock()
	}
	return nil
}

// StopAll stops plugins started by StartAll.
func (r *Registry) StopAll(ctx context.Context) {
	r.parallelMu.Lock()
	plugins := append([]Plugin(nil), r.plugins...)
	started := make(map[string]bool, len(r.started))
	for key, ok := range r.started {
		started[key] = ok
	}
	r.parallelMu.Unlock()
	for _, p := range plugins {
		key := p.Manifest().Key
		if !started[key] {
			continue
		}
		if stopper, ok := p.(Stopper); ok {
			if err := stopper.Stop(ctx); err != nil {
				r.log.Warn().Err(err).Str("plugin", key).Msg("plugin stop failed")
			}
		}
	}
}

// Invalidate refreshes enable and scope caches on the next check.
func (r *Registry) Invalidate() {
	_ = r.Reload()
}

// Reload reads plugin enable/config/scope state without writing records. It is
// safe to call from PocketBase record hooks.
func (r *Registry) Reload() error {
	records, err := r.app.FindAllRecords(pb.CollectionPlugins)
	if err != nil {
		return err
	}
	byKey := make(map[string]*core.Record, len(records))
	enabled := make(map[string]bool, len(records))
	for _, rec := range records {
		key := rec.GetString(pb.FieldPluginKey)
		byKey[key] = rec
		enabled[key] = rec.GetBool(pb.FieldEnabled)
	}
	r.parallelMu.Lock()
	r.records = byKey
	r.enabled = enabled
	r.parallelMu.Unlock()
	return r.reloadScopes()
}

// Enabled reports the global plugin switch.
func (r *Registry) Enabled(key string) bool {
	r.parallelMu.RLock()
	defer r.parallelMu.RUnlock()
	return r.enabled[key]
}

// Allowed is the event bus filter: enabled, then at least one matching scope
// row when scopes are configured. No scope rows means global.
func (r *Registry) Allowed(sub events.Subscription, evt events.Event) bool {
	if sub.System {
		return true
	}
	if sub.Plugin == "" || !r.Enabled(sub.Plugin) {
		return false
	}
	r.refreshScopesIfNeeded()
	r.parallelMu.RLock()
	list := append([]scope(nil), r.scopes[sub.Plugin]...)
	r.parallelMu.RUnlock()
	if len(list) == 0 {
		return true
	}
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		switch s.Type {
		case pb.ScopeGlobal:
			return true
		case pb.ScopeSpace:
			if s.ID == string(evt.RoomID) {
				return true
			}
			for _, space := range evt.SpaceIDs {
				if s.ID == string(space) {
					return true
				}
			}
		case pb.ScopeRoom:
			if s.ID == string(evt.RoomID) {
				return true
			}
		case pb.ScopeUser:
			if s.ID == string(evt.Actor) {
				return true
			}
		case "dm":
			if evt.IsDM {
				return true
			}
		}
	}
	return false
}

// ClaimInvite reports whether an enabled plugin or the core public directory
// feature wants this invite. Publicly joinable rooms are claimed by the
// directory so admins can manage their listing; private rooms need an explicit
// plugin claim.
func (r *Registry) ClaimInvite(roomID id.RoomID, kind string, joinRule event.JoinRule, sender id.UserID) (string, bool) {
	r.parallelMu.RLock()
	plugins := append([]Plugin(nil), r.plugins...)
	r.parallelMu.RUnlock()
	for _, p := range plugins {
		m := p.Manifest()
		if !r.Enabled(m.Key) || !r.scopeAllowsInvite(m.Key, roomID, sender) {
			continue
		}
		claim := false
		for _, k := range m.InviteKinds {
			if k == kind {
				claim = true
				break
			}
		}
		if !claim {
			continue
		}
		if m.InvitePublicOnly && joinRule != event.JoinRulePublic {
			continue
		}
		return m.Key, true
	}
	if (r.bot == nil || r.bot.Settings().DirectoryEnabled) &&
		(kind == pb.RoomTypeSpace || kind == pb.RoomTypeRoom || kind == pb.RoomTypeCall) {
		if joinRule == event.JoinRulePublic {
			return "directory", true
		}
	}
	return "", false
}

// scopeAllowsInvite applies plugin scopes before the room is joined. Only
// global, matching room/space IDs and user scopes can be evaluated here; a
// plugin restricted to a parent space therefore does not claim an unknown
// child room before the bot can verify the hierarchy.
func (r *Registry) scopeAllowsInvite(key string, roomID id.RoomID, sender id.UserID) bool {
	r.refreshScopesIfNeeded()
	r.parallelMu.RLock()
	list := append([]scope(nil), r.scopes[key]...)
	r.parallelMu.RUnlock()
	if len(list) == 0 {
		return true
	}
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		switch s.Type {
		case pb.ScopeGlobal:
			return true
		case pb.ScopeRoom, pb.ScopeSpace:
			if s.ID == string(roomID) {
				return true
			}
		case pb.ScopeUser:
			if s.ID == string(sender) {
				return true
			}
		}
	}
	return false
}

// InstallGates connects the registry to the event bus, tool registry and page
// registry. It is idempotent.
func (r *Registry) InstallGates() {
	if r.bus != nil {
		r.bus.SetFilter(r.Allowed)
	}
	if r.tools != nil {
		r.tools.SetPluginGate(r.Enabled)
	}
	if r.pages != nil {
		r.pages.SetGate(r.Enabled)
	}
}

// List returns plugin rows for the status page.
func (r *Registry) List() []map[string]any {
	r.parallelMu.RLock()
	defer r.parallelMu.RUnlock()
	keys := make([]string, 0, len(r.records))
	for key := range r.records {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		rec := r.records[key]
		out = append(out, map[string]any{
			"key":     key,
			"name":    rec.GetString(pb.FieldName),
			"version": rec.GetString(pb.FieldVersion),
			"enabled": rec.GetBool(pb.FieldEnabled),
		})
	}
	return out
}

func (r *Registry) record(key string) *core.Record {
	r.parallelMu.RLock()
	defer r.parallelMu.RUnlock()
	return r.records[key]
}

func (r *Registry) refreshScopesIfNeeded() {
	if r.app == nil {
		return
	}
	r.parallelMu.RLock()
	fresh := !r.scopesAt.IsZero() && time.Since(r.scopesAt) < 10*time.Second
	r.parallelMu.RUnlock()
	if fresh {
		return
	}
	_ = r.reloadScopes()
}

func (r *Registry) reloadScopes() error {
	if r.app == nil {
		r.parallelMu.Lock()
		r.scopesAt = time.Now()
		r.parallelMu.Unlock()
		return nil
	}
	records, err := r.app.FindAllRecords(pb.CollectionPluginScopes)
	if err != nil {
		return err
	}
	r.parallelMu.RLock()
	ids := make(map[string]string, len(r.records))
	for key, rec := range r.records {
		ids[rec.Id] = key
	}
	r.parallelMu.RUnlock()

	out := make(map[string][]scope)
	for _, rec := range records {
		key := ids[rec.GetString(pb.FieldPlugin)]
		if key == "" {
			continue
		}
		out[key] = append(out[key], scope{
			Type:    rec.GetString(pb.FieldScopeType),
			ID:      rec.GetString(pb.FieldScopeID),
			Enabled: rec.GetBool(pb.FieldEnabled),
		})
	}
	r.parallelMu.Lock()
	r.scopes = out
	r.scopesAt = time.Now()
	r.parallelMu.Unlock()
	return nil
}
