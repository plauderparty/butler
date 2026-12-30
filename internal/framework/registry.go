// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
)

// RegisteredTrigger is a feature-owned chat trigger. The feature key scopes
// the assistant view to that feature when the trigger matches.
type RegisteredTrigger struct {
	Feature string
	Name    string
	Match   func(text string) (remaining string, matched bool)
}

type Registry struct {
	mu        sync.RWMutex
	features  map[string]Feature
	manifests map[string]Manifest
	commands  map[string]map[string]CommandSpec
	hosts     map[string]*Host
	bot       *matrix.Bot
	store     *store.Store
	triggers  []RegisteredTrigger
	order     []string
	wg        sync.WaitGroup
}

func NewRegistry() *Registry {
	return &Registry{
		features:  make(map[string]Feature),
		manifests: make(map[string]Manifest),
		commands:  make(map[string]map[string]CommandSpec),
		hosts:     make(map[string]*Host),
	}
}

func NewStore(app core.App) *store.Store { return store.New(app) }

// Add validates and stores a feature. Register/host wiring happens separately
// so the app can construct all framework services first.
func (r *Registry) Add(f Feature) error {
	m := f.Manifest()
	if m.Key == "" || m.Name == "" {
		return fmt.Errorf("feature manifest requires key and name")
	}
	if m.ChannelAccess != ChannelInherit && m.ChannelAccess != ChannelAllowlist {
		return fmt.Errorf("feature %s: invalid channel access %q", m.Key, m.ChannelAccess)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.features[m.Key]; exists {
		return fmt.Errorf("duplicate feature %s", m.Key)
	}
	r.features[m.Key] = f
	r.manifests[m.Key] = m
	r.order = append(r.order, m.Key)
	return nil
}

func (r *Registry) RegisterAll(bot *matrix.Bot, sp *spaces.Service, fj *forcedjoin.Service, bus *events.Bus, st *store.Store) error {
	r.mu.RLock()
	keys := append([]string(nil), r.order...)
	features := make(map[string]Feature, len(r.features))
	for key, f := range r.features {
		features[key] = f
	}
	r.mu.RUnlock()
	registeredTriggers := make([]RegisteredTrigger, 0)
	triggerNames := make(map[string]string)
	for _, key := range keys {
		f := features[key]
		host := newHost(key, bot, sp, fj, bus, st, r)
		if err := f.Register(host); err != nil {
			return fmt.Errorf("register feature %s: %w", key, err)
		}
		for _, trigger := range host.triggers {
			if owner, exists := triggerNames[trigger.Name]; exists {
				return fmt.Errorf("chat trigger %s: registered by %s and %s", trigger.Name, owner, key)
			}
			triggerNames[trigger.Name] = key
			registeredTriggers = append(registeredTriggers, RegisteredTrigger{
				Feature: key, Name: trigger.Name, Match: trigger.Match,
			})
		}
		r.mu.Lock()
		r.commands[key] = host.commands
		r.hosts[key] = host
		r.mu.Unlock()
	}
	if err := validateModelCatalog(keys, r.manifests, r.commands); err != nil {
		return err
	}
	r.mu.Lock()
	r.triggers = registeredTriggers
	r.bot = bot
	r.store = st
	r.mu.Unlock()
	if bot != nil {
		bot.SetDeliveryGuard(newDeliveryGuard(bot, st, r))
	}
	return nil
}

// validateModelCatalog enforces handcrafted, collision-free model metadata for
// every command exposed to chat. It runs after features register so errors
// fail startup instead of silently exposing a bloated or ambiguous tool list.
func validateModelCatalog(keys []string, manifests map[string]Manifest, commands map[string]map[string]CommandSpec) error {
	owners := make(map[string]string)
	for _, key := range keys {
		manifest := manifests[key]
		for name, spec := range commands[key] {
			if manifest.Chat && !spec.HiddenFromChat {
				if spec.Model == nil {
					return fmt.Errorf("feature %s command %s requires a model hint for chat", key, name)
				}
				if owner, exists := owners[spec.Model.Name]; exists {
					return fmt.Errorf("model tool name %q is used by %s and %s.%s", spec.Model.Name, owner, key, name)
				}
				owners[spec.Model.Name] = key + "." + name
			}
		}
	}
	return nil
}

// StartAll starts feature workers registered through Host.OnStart.
func (r *Registry) StartAll(ctx context.Context) {
	r.mu.RLock()
	keys := append([]string(nil), r.order...)
	hosts := make(map[string]*Host, len(r.hosts))
	for k, h := range r.hosts {
		hosts[k] = h
	}
	r.mu.RUnlock()
	for _, key := range keys {
		h := hosts[key]
		if h == nil {
			continue
		}
		h.mu.Lock()
		starters := append([]func(context.Context){}, h.starters...)
		h.mu.Unlock()
		for _, fn := range starters {
			r.wg.Add(1)
			go func(fn func(context.Context)) {
				defer r.wg.Done()
				fn(ctx)
			}(fn)
		}
	}
}

func (r *Registry) Wait() { r.wg.Wait() }

func (r *Registry) Manifest(key string) (Manifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.manifests[key]
	return m, ok
}

func (r *Registry) Command(featureKey, name string) (CommandSpec, Manifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	spec, ok := r.commands[featureKey][name]
	if !ok {
		return CommandSpec{}, Manifest{}, false
	}
	m, ok := r.manifests[featureKey]
	return spec, m, ok
}

func (r *Registry) DefaultCommand(featureKey string) (CommandSpec, Manifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, spec := range r.commands[featureKey] {
		if spec.Default {
			m, ok := r.manifests[featureKey]
			return spec, m, ok
		}
	}
	return CommandSpec{}, Manifest{}, false
}

func (r *Registry) Commands(featureKey string) []CommandSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]CommandSpec, 0, len(r.commands[featureKey]))
	for _, spec := range r.commands[featureKey] {
		out = append(out, spec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ChatTriggers returns feature-declared address triggers in registration order.
func (r *Registry) ChatTriggers() []RegisteredTrigger {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]RegisteredTrigger(nil), r.triggers...)
}

func (r *Registry) Store() *store.Store {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.store
}

func (r *Registry) Features() []Manifest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Manifest, 0, len(r.manifests))
	for _, key := range r.order {
		out = append(out, r.manifests[key])
	}
	return out
}
