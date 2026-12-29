// SPDX-License-Identifier: GPL-3.0-or-later

// Package feature is the compiled-in feature framework. A feature declares its
// hardcoded permission role, registers commands and lifecycle hooks, and gets
// scoped settings through the host. Permissions, target expansion, parsing and
// replies are handled by the framework.
package feature

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
)

type Manifest struct {
	Key         string
	Name        string
	Description string
	Role        access.Role
}

type Feature interface {
	Manifest() Manifest
	Register(*Host) error
}

type Target struct {
	Kind  spaces.Kind
	ID    id.RoomID
	Nodes []spaces.Node
}

type Response struct {
	Text string
}

type CommandHandler func(context.Context, *CommandContext) (Response, error)

// ParameterType controls how a command parameter is parsed and described.
// Parameters are single Matrix-safe tokens; free-form text is deliberately not
// accepted because the same definitions drive the command line and assistant.
type ParameterType string

const (
	ParameterWord ParameterType = "word"
	ParameterUser ParameterType = "user"
	ParameterEnum ParameterType = "enum"
)

// Parameter describes one command argument. The order of Parameters is also
// the positional order used by the !butler command syntax.
type Parameter struct {
	Name     string        `json:"name"`
	Summary  string        `json:"summary"`
	Type     ParameterType `json:"type"`
	Required bool          `json:"required"`
	Values   []string      `json:"values,omitempty"` // canonical values for ParameterEnum
}

// Effect declares whether a command may be executed directly by the assistant.
// Commands that change state require an explicit framework-owned confirmation
// before the assistant may run them.
type Effect string

const (
	EffectReadOnly    Effect = "read"
	EffectChange      Effect = "change"
	EffectDestructive Effect = "destructive"
)

// Arguments contains validated, canonical command arguments keyed by the
// parameter names declared in CommandSpec.Parameters.
type Arguments map[string]string

func (a Arguments) String(name string) string { return a[name] }

// ChatTrigger lets a feature declare an additional way a message can address
// the assistant, such as a word, prefix or every message. It only changes how
// a message is recognised and which text remains; sender eligibility, role
// checks and confirmations remain enforced by the command router.
type ChatTrigger struct {
	Name  string
	Match func(text string) (remaining string, matched bool)
}

type CommandSpec struct {
	Name       string
	Summary    string
	Targets    []spaces.Kind // empty means both Space and room
	Parameters []Parameter
	Effect     Effect
	// Default marks the feature's fallback command used when the first argument
	// is not a registered command name (or no command argument is given).
	Default bool
	Handler CommandHandler
}

// ValidateArguments validates an untrusted named argument set against the
// command declaration and returns canonical values. Missing optional values
// are omitted from the result.
func (s CommandSpec) ValidateArguments(input map[string]string) (Arguments, error) {
	known := make(map[string]Parameter, len(s.Parameters))
	for _, p := range s.Parameters {
		known[p.Name] = p
	}
	for name := range input {
		if _, ok := known[name]; !ok {
			return nil, fmt.Errorf("unknown parameter %q", name)
		}
	}
	out := make(Arguments)
	for _, p := range s.Parameters {
		raw, supplied := input[p.Name]
		if !supplied {
			if p.Required {
				return nil, fmt.Errorf("%s is required", p.Name)
			}
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return nil, fmt.Errorf("%s must not be empty", p.Name)
		}
		if len([]rune(raw)) > 255 || strings.IndexFunc(raw, func(r rune) bool {
			return r == '\n' || r == '\r' || r == '\t' || r == '\x00' || r == 0x7f
		}) >= 0 || strings.ContainsAny(raw, " \t\r\n") {
			return nil, fmt.Errorf("%s must be one token without control characters", p.Name)
		}
		switch p.Type {
		case ParameterWord, ParameterUser:
			out[p.Name] = raw
		case ParameterEnum:
			found := ""
			for _, value := range p.Values {
				if strings.EqualFold(value, raw) {
					found = value
					break
				}
			}
			if found == "" {
				return nil, fmt.Errorf("%s must be one of: %s", p.Name, strings.Join(p.Values, ", "))
			}
			out[p.Name] = found
		default:
			return nil, fmt.Errorf("%s has unsupported type %q", p.Name, p.Type)
		}
	}
	return out, nil
}

type CommandContext struct {
	Bot        *matrix.Bot
	Feature    string
	Actor      id.UserID
	Role       access.Role
	SourceRoom id.RoomID
	InDM       bool
	Target     Target
	Arguments  Arguments
}

type Host struct {
	key        string
	bot        *matrix.Bot
	spaces     *spaces.Service
	forcedJoin *forcedjoin.Service
	bus        *events.Bus
	store      *Store
	mu         sync.Mutex
	commands   map[string]CommandSpec
	triggers   []ChatTrigger
	starters   []func(context.Context)
}

func (h *Host) Bot() *matrix.Bot                { return h.bot }
func (h *Host) Spaces() *spaces.Service         { return h.spaces }
func (h *Host) ForcedJoin() *forcedjoin.Service { return h.forcedJoin }

// ChatTrigger registers an additional assistant address trigger for this
// feature. Names are unique across compiled features.
func (h *Host) ChatTrigger(trigger ChatTrigger) error {
	if !validIdentifier(trigger.Name) || trigger.Match == nil {
		return fmt.Errorf("feature %s: chat trigger requires lowercase name and match function", h.key)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, existing := range h.triggers {
		if existing.Name == trigger.Name {
			return fmt.Errorf("feature %s: duplicate chat trigger %s", h.key, trigger.Name)
		}
	}
	h.triggers = append(h.triggers, trigger)
	return nil
}

func (h *Host) Subscribe(sub events.Subscription) {
	if sub.Name == "" {
		sub.Name = h.key
	}
	h.bus.Subscribe(sub)
}

// Setting returns this feature's setting for one target.
func (h *Host) Setting(targetType spaces.Kind, targetID id.RoomID) (Setting, bool, error) {
	return h.store.Get(h.key, targetType, targetID)
}

// SetEnabled persists this feature's enabled flag and optional config for one target.
func (h *Host) SetEnabled(targetType spaces.Kind, targetID id.RoomID, enabled bool, cfg any, actor id.UserID) error {
	return h.store.Set(h.key, targetType, targetID, enabled, cfg, actor)
}

// Enabled reports whether this feature is enabled for one target.
func (h *Host) Enabled(targetType spaces.Kind, targetID id.RoomID) (bool, error) {
	st, ok, err := h.store.Get(h.key, targetType, targetID)
	if err != nil {
		return false, err
	}
	return ok && st.Enabled, nil
}

// EnabledSettings returns all enabled settings scoped to this feature.
func (h *Host) EnabledSettings() ([]Setting, error) {
	return h.store.Enabled(h.key)
}

// Settings returns every explicit setting scoped to this feature, including
// explicit opt-outs. Callers that implement automatic publication need both.
func (h *Host) Settings() ([]Setting, error) {
	return h.store.List(h.key)
}

// OnStart registers a background worker. It is invoked once after Matrix and
// the event bus are ready. Workers must return when ctx is cancelled.
func (h *Host) OnStart(fn func(context.Context)) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	h.starters = append(h.starters, fn)
	h.mu.Unlock()
}

func (h *Host) Command(spec CommandSpec) error {
	if err := validateCommandSpec(spec); err != nil {
		return fmt.Errorf("feature %s: %w", h.key, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.commands == nil {
		h.commands = make(map[string]CommandSpec)
	}
	if _, exists := h.commands[spec.Name]; exists {
		return fmt.Errorf("feature %s: duplicate command %s", h.key, spec.Name)
	}
	if spec.Default {
		for name, existing := range h.commands {
			if existing.Default {
				return fmt.Errorf("feature %s: commands %s and %s cannot both be the default", h.key, name, spec.Name)
			}
		}
	}
	h.commands[spec.Name] = spec
	return nil
}

func validIdentifier(value string) bool {
	if value == "" || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for i := 1; i < len(value); i++ {
		c := value[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validateCommandSpec(spec CommandSpec) error {
	if !validIdentifier(spec.Name) || spec.Handler == nil {
		return errors.New("command name (lowercase identifier) and handler are required")
	}
	if spec.Summary == "" {
		return errors.New("command summary is required")
	}
	switch spec.Effect {
	case EffectReadOnly, EffectChange, EffectDestructive:
	default:
		return fmt.Errorf("command %s has invalid effect %q", spec.Name, spec.Effect)
	}
	for _, kind := range spec.Targets {
		if kind != spaces.KindSpace && kind != spaces.KindRoom {
			return fmt.Errorf("command %s has invalid target kind %q", spec.Name, kind)
		}
	}
	seen := make(map[string]bool, len(spec.Parameters))
	for _, p := range spec.Parameters {
		if !validIdentifier(p.Name) || p.Summary == "" {
			return fmt.Errorf("command %s parameter requires lowercase identifier name and summary", spec.Name)
		}
		if seen[p.Name] {
			return fmt.Errorf("command %s has duplicate parameter %s", spec.Name, p.Name)
		}
		seen[p.Name] = true
		switch p.Type {
		case ParameterWord, ParameterUser:
			if len(p.Values) > 0 {
				return fmt.Errorf("command %s parameter %s: values require enum type", spec.Name, p.Name)
			}
		case ParameterEnum:
			if len(p.Values) == 0 {
				return fmt.Errorf("command %s enum parameter %s requires values", spec.Name, p.Name)
			}
			values := make(map[string]bool, len(p.Values))
			for _, value := range p.Values {
				if value == "" || len(value) > 255 || strings.IndexFunc(value, unicode.IsControl) >= 0 || strings.ContainsAny(value, " \t\r\n") || values[strings.ToLower(value)] {
					return fmt.Errorf("command %s enum parameter %s has invalid value %q", spec.Name, p.Name, value)
				}
				values[strings.ToLower(value)] = true
			}
		default:
			return fmt.Errorf("command %s parameter %s has invalid type %q", spec.Name, p.Name, p.Type)
		}
	}
	return nil
}

type Registry struct {
	mu        sync.RWMutex
	features  map[string]Feature
	manifests map[string]Manifest
	commands  map[string]map[string]CommandSpec
	hosts     map[string]*Host
	triggers  []ChatTrigger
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

// Add validates and stores a feature. Register/host wiring happens separately
// so the app can construct all framework services first.
func (r *Registry) Add(f Feature) error {
	m := f.Manifest()
	if m.Key == "" || m.Name == "" {
		return fmt.Errorf("feature manifest requires key and name")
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

func (r *Registry) RegisterAll(bot *matrix.Bot, sp *spaces.Service, fj *forcedjoin.Service, bus *events.Bus, store *Store) error {
	r.mu.RLock()
	keys := append([]string(nil), r.order...)
	features := make(map[string]Feature, len(r.features))
	for key, f := range r.features {
		features[key] = f
	}
	r.mu.RUnlock()
	registeredTriggers := make([]ChatTrigger, 0)
	triggerNames := make(map[string]string)
	for _, key := range keys {
		f := features[key]
		host := &Host{key: key, bot: bot, spaces: sp, forcedJoin: fj, bus: bus, store: store, commands: make(map[string]CommandSpec)}
		if err := f.Register(host); err != nil {
			return fmt.Errorf("register feature %s: %w", key, err)
		}
		for _, trigger := range host.triggers {
			if owner, exists := triggerNames[trigger.Name]; exists {
				return fmt.Errorf("chat trigger %s: registered by %s and %s", trigger.Name, owner, key)
			}
			triggerNames[trigger.Name] = key
			registeredTriggers = append(registeredTriggers, trigger)
		}
		r.mu.Lock()
		r.commands[key] = host.commands
		r.hosts[key] = host
		r.mu.Unlock()
	}
	r.mu.Lock()
	r.triggers = registeredTriggers
	r.mu.Unlock()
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
		var starters []func(context.Context)
		starters = append(starters, h.starters...)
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

// Wait blocks until all feature workers have returned after cancellation.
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

// DefaultCommand returns the feature's fallback command, if one is registered.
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
func (r *Registry) ChatTriggers() []ChatTrigger {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]ChatTrigger(nil), r.triggers...)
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

// Store persists feature settings keyed by feature and target.
type Store struct {
	app core.App
}

type Setting struct {
	Feature    string
	TargetType spaces.Kind
	TargetID   id.RoomID
	Enabled    bool
	Config     json.RawMessage
	ChangedBy  id.UserID
	ChangedAt  string
}

func NewStore(app core.App) *Store { return &Store{app: app} }

var settingTargetFilter = pb.And(
	pb.Eq(pb.FieldFeature, "f"),
	pb.Eq(pb.FieldTargetType, "t"),
	pb.Eq(pb.FieldTargetID, "id"),
)

func (s *Store) Get(featureKey string, targetType spaces.Kind, targetID id.RoomID) (Setting, bool, error) {
	rec, err := s.app.FindFirstRecordByFilter(pb.CollectionFeatureSettings, settingTargetFilter,
		map[string]any{"f": featureKey, "t": string(targetType), "id": string(targetID)})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Setting{}, false, nil
		}
		return Setting{}, false, err
	}
	return settingFromRecord(rec), true, nil
}

func (s *Store) Set(featureKey string, targetType spaces.Kind, targetID id.RoomID, enabled bool, cfg any, actor id.UserID) error {
	rec, created, err := recordutil.FindOrNew(s.app, pb.CollectionFeatureSettings, settingTargetFilter,
		dbx.Params{"f": featureKey, "t": string(targetType), "id": string(targetID)})
	if err != nil {
		return err
	}
	if created {
		rec.Set(pb.FieldFeature, featureKey)
		rec.Set(pb.FieldTargetType, string(targetType))
		rec.Set(pb.FieldTargetID, string(targetID))
	}
	rec.Set(pb.FieldEnabled, enabled)
	if cfg != nil {
		if err := recordutil.SetJSON(rec, pb.FieldConfig, cfg); err != nil {
			return err
		}
	}
	rec.Set(pb.FieldChangedBy, string(actor))
	rec.Set(pb.FieldChangedAt, pb.Now())
	return s.app.Save(rec)
}

func (s *Store) List(featureKey string) ([]Setting, error) {
	records, err := s.app.FindRecordsByFilter(pb.CollectionFeatureSettings,
		pb.Eq(pb.FieldFeature, "f"), pb.FieldTargetType+","+pb.FieldTargetID, 1000, 0, map[string]any{"f": featureKey})
	if err != nil {
		return nil, err
	}
	out := make([]Setting, 0, len(records))
	for _, rec := range records {
		out = append(out, settingFromRecord(rec))
	}
	return out, nil
}

func (s *Store) Enabled(featureKey string) ([]Setting, error) {
	all, err := s.List(featureKey)
	if err != nil {
		return nil, err
	}
	out := make([]Setting, 0, len(all))
	for _, st := range all {
		if st.Enabled {
			out = append(out, st)
		}
	}
	return out, nil
}

func settingFromRecord(rec *core.Record) Setting {
	st := Setting{
		Feature:    rec.GetString(pb.FieldFeature),
		TargetType: spaces.Kind(rec.GetString(pb.FieldTargetType)),
		TargetID:   id.RoomID(rec.GetString(pb.FieldTargetID)),
		Enabled:    rec.GetBool(pb.FieldEnabled),
		ChangedBy:  id.UserID(rec.GetString(pb.FieldChangedBy)),
	}
	if data, err := recordutil.FieldJSON(rec, pb.FieldConfig); err == nil {
		st.Config = data
	}
	if at := pb.TimeOf(rec, pb.FieldChangedAt); !at.IsZero() {
		st.ChangedAt = at.UTC().Format("2006-01-02 15:04 UTC")
	}
	return st
}

// DecodeConfig decodes a feature's stored JSON config into out.
func (st Setting) DecodeConfig(out any) error {
	if len(st.Config) == 0 {
		return nil
	}
	return json.Unmarshal(st.Config, out)
}
