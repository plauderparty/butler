// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/id"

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

// RegisteredCommand pairs one executable command with the feature that owns
// its authorization, policy and handler.
// FollowUpHandler handles a feature-owned pending question in the actor and
// room where it was asked. A handled answer never reaches the assistant.
type FollowUpHandler func(ctx context.Context, actor id.UserID, roomID id.RoomID, body string) (handled bool, reply string)

type RegisteredFollowUp struct {
	Feature string
	Handler FollowUpHandler
}

type RegisteredCommand struct {
	Spec     CommandSpec
	Manifest Manifest
}

type routeEntry struct {
	tokens []string
	id     string
}

type Registry struct {
	mu               sync.RWMutex
	features         map[string]Feature
	manifests        map[string]Manifest
	commands         map[string]map[string]CommandSpec
	hosts            map[string]*Host
	bot              *matrix.Bot
	store            *store.Store
	triggers         []RegisteredTrigger
	followUps        []RegisteredFollowUp
	chatContexts     map[string]ChatContextProvider
	messageObservers []registeredMessageObserver
	order            []string
	wg               sync.WaitGroup

	byID       map[string]RegisteredCommand
	routes     []routeEntry
	defaults   map[string]string
	aliases    map[string]string
	groups     map[string]CommandGroupSpec
	groupPaths [][]string
}

func NewRegistry() *Registry {
	return &Registry{
		features:     make(map[string]Feature),
		manifests:    make(map[string]Manifest),
		commands:     make(map[string]map[string]CommandSpec),
		hosts:        make(map[string]*Host),
		chatContexts: make(map[string]ChatContextProvider),
		byID:         make(map[string]RegisteredCommand),
		aliases:      make(map[string]string),
		groups:       make(map[string]CommandGroupSpec),
	}
}

func NewStore(app core.App) *store.Store { return store.New(app) }

func (r *Registry) AddFollowUp(feature string, handler FollowUpHandler) {
	if handler == nil {
		return
	}
	r.mu.Lock()
	r.followUps = append(r.followUps, RegisteredFollowUp{Feature: feature, Handler: handler})
	r.mu.Unlock()
}

// FollowUps returns a stable snapshot of feature reply handlers.
func (r *Registry) FollowUps() []RegisteredFollowUp {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]RegisteredFollowUp(nil), r.followUps...)
}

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
	chatContexts := make(map[string]ChatContextProvider)
	groupSpecs := make([]CommandGroupSpec, 0)
	for _, key := range keys {
		f := features[key]
		host := newHost(key, bot, sp, fj, bus, st, r)
		if err := f.Register(host); err != nil {
			return fmt.Errorf("register feature %s: %w", key, err)
		}
		if host.chatContext != nil {
			chatContexts[key] = host.chatContext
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
		groupSpecs = append(groupSpecs, host.groups...)
		r.mu.Lock()
		r.commands[key] = host.commands
		r.hosts[key] = host
		r.mu.Unlock()
	}
	if err := r.buildCommandIndex(keys, groupSpecs); err != nil {
		return err
	}
	if err := validateModelCatalog(keys, r.manifests, r.commands); err != nil {
		return err
	}
	r.mu.Lock()
	r.triggers = registeredTriggers
	r.chatContexts = chatContexts
	r.bot = bot
	r.store = st
	r.mu.Unlock()
	if bot != nil {
		bot.SetDeliveryGuard(newDeliveryGuard(bot, sp, st, r))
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

func pathKey(path []string) string { return strings.Join(path, "\x00") }

func (r *Registry) buildCommandIndex(keys []string, declared []CommandGroupSpec) error {
	groups := make(map[string]CommandGroupSpec)
	for _, group := range declared {
		key := pathKey(group.Path)
		if existing, ok := groups[key]; ok {
			if existing.Summary != group.Summary || existing.Order != group.Order {
				return fmt.Errorf("command group %s has conflicting declarations", strings.Join(group.Path, " "))
			}
			continue
		}
		groups[key] = CommandGroupSpec{
			Path: append([]string(nil), group.Path...), Summary: group.Summary, Order: group.Order,
		}
	}
	byID := make(map[string]RegisteredCommand)
	commandPaths := make(map[string]string)
	groupPaths := make(map[string][]string)
	defaults := make(map[string]string)
	aliases := make(map[string]string)
	routes := make([]routeEntry, 0)

	for _, key := range keys {
		for _, spec := range r.commands[key] {
			if existing, ok := byID[spec.ID()]; ok {
				return fmt.Errorf("command %s is registered by both %s and %s", spec.ID(), existing.Manifest.Key, key)
			}
			byID[spec.ID()] = RegisteredCommand{Spec: spec, Manifest: r.manifests[key]}
			for _, alias := range spec.Aliases {
				if alias == "" || alias == "butler" || !validIdentifier(alias) {
					return fmt.Errorf("command %s has invalid alias %q", spec.ID(), alias)
				}
				if spec.DirectOnly || !spec.ContextOnly {
					return fmt.Errorf("command %s: shorthands require a ContextOnly member command", spec.ID())
				}
				if existing, exists := aliases[alias]; exists {
					return fmt.Errorf("command shorthand %s is registered by both %s and %s", alias, existing, spec.ID())
				}
				aliases[alias] = spec.ID()
			}
			commandPaths[pathKey(spec.Path())] = spec.ID()
			routes = append(routes, routeEntry{tokens: spec.Path(), id: spec.ID()})
			for depth := 1; depth < len(spec.Path()); depth++ {
				path := append([]string(nil), spec.Path()[:depth]...)
				groupPaths[pathKey(path)] = path
				if _, ok := groups[pathKey(path)]; !ok {
					groups[pathKey(path)] = CommandGroupSpec{Path: path}
				}
			}
			if spec.Default {
				parentPath := spec.Path()[:len(spec.Path())-1]
				parent := pathKey(parentPath)
				if existing, ok := defaults[parent]; ok {
					return fmt.Errorf("command group %s has multiple defaults: %s and %s", strings.Join(parentPath, " "), existing, spec.ID())
				}
				defaults[parent] = spec.ID()
			}
		}
	}
	for id, entry := range byID {
		pathTokens := entry.Spec.Path()
		for depth := 1; depth < len(pathTokens); depth++ {
			if leaf, ok := commandPaths[pathKey(pathTokens[:depth])]; ok {
				return fmt.Errorf("command %s cannot also contain command %s", leaf, id)
			}
		}
	}
	for key := range groups {
		if _, command := commandPaths[key]; command {
			return fmt.Errorf("command path %s is both a command and a group", strings.Join(groups[key].Path, " "))
		}
	}
	groupPathList := make([][]string, 0, len(groupPaths))
	for key := range groupPaths {
		groupPathList = append(groupPathList, groups[key].Path)
	}
	sort.Slice(groupPathList, func(i, j int) bool {
		if len(groupPathList[i]) != len(groupPathList[j]) {
			return len(groupPathList[i]) > len(groupPathList[j])
		}
		return pathKey(groupPathList[i]) < pathKey(groupPathList[j])
	})

	r.mu.Lock()
	r.byID = byID
	r.routes = routes
	r.defaults = defaults
	r.aliases = aliases
	r.groups = groups
	r.groupPaths = groupPathList
	r.mu.Unlock()
	return nil
}

// Command resolves the single canonical command identifier.
func (r *Registry) Command(id string) (CommandSpec, Manifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.byID[id]
	if !ok {
		return CommandSpec{}, Manifest{}, false
	}
	return entry.Spec, entry.Manifest, true
}

// MatchCommand returns the longest canonical command path prefix.
func (r *Registry) MatchCommand(tokens []string) (CommandSpec, Manifest, int, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	bestLen := -1
	bestID := ""
	for _, route := range r.routes {
		if len(route.tokens) > len(tokens) || len(route.tokens) <= bestLen {
			continue
		}
		matched := true
		for i := range route.tokens {
			if !strings.EqualFold(route.tokens[i], tokens[i]) {
				matched = false
				break
			}
		}
		if matched {
			bestLen, bestID = len(route.tokens), route.id
		}
	}
	if bestLen < 0 {
		return CommandSpec{}, Manifest{}, 0, false
	}
	entry := r.byID[bestID]
	return entry.Spec, entry.Manifest, bestLen, true
}

// MatchAlias resolves an exact command shorthand token (without a leading !).
func (r *Registry) MatchAlias(token string) (string, CommandSpec, Manifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.aliases[strings.ToLower(strings.TrimSpace(token))]
	if !ok {
		return "", CommandSpec{}, Manifest{}, false
	}
	entry := r.byID[id]
	return entry.Manifest.Key, entry.Spec, entry.Manifest, true
}

// CanonicalCommand recognizes the canonical !butler prefix and returns the
// command text after it. The router and features use this one parser.
func (r *Registry) CanonicalCommand(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "!butler") {
		return "", false
	}
	rest := strings.TrimPrefix(text, "!butler")
	if rest != "" && rest[0] != ' ' && rest[0] != '\n' && rest[0] != '\t' {
		return "", false
	}
	return strings.TrimSpace(rest), true
}

// ParseShorthand recognizes an exact registered shorthand at the start of a
// human message and returns the command plus its remaining arguments.
func (r *Registry) ParseShorthand(text string) (CommandSpec, Manifest, []string, bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "!") {
		return CommandSpec{}, Manifest{}, nil, false
	}
	fields := strings.Fields(strings.TrimPrefix(text, "!"))
	if len(fields) == 0 {
		return CommandSpec{}, Manifest{}, nil, false
	}
	_, spec, manifest, ok := r.MatchAlias(fields[0])
	if !ok {
		return CommandSpec{}, Manifest{}, nil, false
	}
	return spec, manifest, fields[1:], true
}

// IsCommandText reports whether a human message starts with the canonical
// !butler syntax or a registered shorthand. It does not authorize or execute.
func (r *Registry) IsCommandText(text string) bool {
	if _, ok := r.CanonicalCommand(text); ok {
		return true
	}
	_, _, _, ok := r.ParseShorthand(text)
	return ok
}

// MatchGroup returns the longest canonical group prefix of tokens.
func (r *Registry) MatchGroup(tokens []string) ([]string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, path := range r.groupPaths {
		if len(path) > len(tokens) {
			continue
		}
		matched := true
		for i := range path {
			if !strings.EqualFold(path[i], tokens[i]) {
				matched = false
				break
			}
		}
		if matched {
			return append([]string(nil), path...), true
		}
	}
	return nil, false
}

// Group returns presentation metadata for a group path.
func (r *Registry) Group(path []string) (CommandGroupSpec, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	group, ok := r.groups[pathKey(path)]
	if !ok {
		return CommandGroupSpec{}, false
	}
	group.Path = append([]string(nil), group.Path...)
	return group, true
}

// DefaultCommandAt returns the unique default command directly under path.
func (r *Registry) DefaultCommandAt(path []string) (CommandSpec, Manifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.defaults[pathKey(path)]
	if !ok {
		return CommandSpec{}, Manifest{}, false
	}
	entry := r.byID[id]
	return entry.Spec, entry.Manifest, true
}

// AllCommands returns every executable command with its owning manifest.
func (r *Registry) AllCommands() []RegisteredCommand {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]RegisteredCommand, 0, len(r.byID))
	for _, entry := range r.byID {
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool {
		return pathKey(out[i].Spec.Path()) < pathKey(out[j].Spec.Path())
	})
	return out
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
				defer func() {
					if rec := recover(); rec != nil {
						h.log.Error().Interface("panic", rec).Msg("feature worker panicked")
					}
				}()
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

func (r *Registry) Commands(featureKey string) []CommandSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]CommandSpec, 0, len(r.commands[featureKey]))
	for _, spec := range r.commands[featureKey] {
		out = append(out, spec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return pathKey(out[i].Path()) < pathKey(out[j].Path())
	})
	return out
}

// ChatContext returns a feature's registered read-only assistant context
// provider, if any.
func (r *Registry) ChatContext(featureKey string) (ChatContextProvider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	provider, ok := r.chatContexts[featureKey]
	return provider, ok && provider != nil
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
